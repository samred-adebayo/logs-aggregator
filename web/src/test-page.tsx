// What the page's tests share: a hub that answers by hand, and a browser's layout.
import { cleanup, render, screen, within } from "@solidjs/testing-library";
import { afterEach, beforeEach, vi } from "vite-plus/test";

import type { Container, Line } from "./api";
import { App } from "./App";

type Reply = { status?: number; body: unknown; headers?: Record<string, string> };

/** An event as the hub writes it. */
export const eventBytes = (event: string, data: unknown) =>
  new TextEncoder().encode(`event: ${event}\ndata: ${JSON.stringify(data)}\n\n`);

/** One live stream. It says nothing about why it failed. */
export class FakeStream {
  closed = false;
  answer: Response;
  private out!: ReadableStreamDefaultController<Uint8Array>;
  constructor(
    readonly url: URL,
    signal: AbortSignal,
  ) {
    this.answer = new Response(
      new ReadableStream({ start: (out) => void (this.out = out) }),
    );
    signal.addEventListener("abort", () => this.fail());
  }
  /** Sends bytes as they are, such as a part of an event. */
  send(bytes: Uint8Array) {
    if (!this.closed) this.out.enqueue(bytes);
  }
  say(event: "ready" | "lines" | "beat" | "reset", data: unknown) {
    this.send(eventBytes(event, data));
  }
  ready = () => this.say("ready", { position: this.url.searchParams.get("after") });
  lines = (position: string, ...lines: Line[]) => this.say("lines", { position, lines });
  fail() {
    if (this.closed) return;
    this.closed = true;
    this.out.error(new TypeError("network error"));
  }
}

/** One request for the error counts. */
export interface Counting {
  url: URL;
  /** The start time it asked with, in milliseconds. */
  since: number;
  /** Without a reply it gets the counts as they were when it was made. */
  reply: (r?: Reply) => void;
}

/**
 * A hub whose every answer the test gives by hand. Only the error counts, which the
 * page asks for by itself, are answered at once.
 */
class FakeHub {
  /** The requests for error counts. They are not in `asked` or `refused`. */
  counting: Counting[] = [];
  /** What a container's count since a time is. `null` is "not known yet". */
  errors: (c: Container, since: number) => number | null = () => 0;
  /** The containers the counts name. Undefined: those of the last plain answer. */
  listed: Container[] | undefined;
  private known: Container[] = [];
  /** Keeps the answers to the counts back, until the test calls `reply`. */
  hold = false;

  private countErrors(url: URL, signal: AbortSignal): Promise<Response> {
    const since = Date.parse(url.searchParams.get("errors_since")!);
    let answer!: (r: Response) => void;
    let fail!: (e: unknown) => void;
    const response = new Promise<Response>((resolve, reject) => {
      answer = resolve;
      fail = reject;
    });
    const containers = (this.listed ?? this.known).map((c) => ({
      ...c,
      errors: this.errors(c, since),
    }));
    const reply = ({ status = 200, body, headers }: Reply = { body: { containers } }) =>
      answer(new Response(JSON.stringify(body), { status, headers }));
    this.counting.push({ url, since, reply });
    if (!this.up) fail(new TypeError("Failed to fetch"));
    else if (this.password && !this.loggedIn) {
      reply({ status: 401, body: { error: "log in first" } });
    } else if (this.silent) {
      signal.addEventListener("abort", () => fail(signal.reason as Error));
    } else if (!this.hold) reply();
    return response;
  }

  refused: URL[] = [];
  asked: {
    url: URL;
    init: RequestInit;
    signal: AbortSignal;
    reply: (r: Reply) => void;
  }[] = [];

  /** Whether it can be reached. A stopped hub refuses every request. */
  up = true;
  /** The status a proxy in front of it answers with while it is down, if there is one. */
  proxy: number | undefined;
  /** Whether it accepts requests and then never answers them. */
  silent = false;

  /** Whether it has a password, and whether this browser is logged in. */
  password = false;
  loggedIn = true;
  /** Whether the browser still sends a login that no longer counts. */
  expired = false;
  /** How often the page asked about that. The answer comes by itself. */
  sessions = 0;

  fetch = (input: string, init?: RequestInit) => {
    const url = new URL(input, "http://hub");
    if (url.pathname === "/api/live") {
      const stream = new FakeStream(url, init!.signal!);
      this.streams.push(stream);
      if (this.up) return Promise.resolve(stream.answer);
      stream.fail();
      return Promise.reject(new TypeError("Failed to fetch"));
    }
    if (this.up && url.pathname === "/api/session") {
      this.sessions++;
      return Promise.resolve(
        Response.json({
          password: this.password,
          logged_in: this.loggedIn,
          expired: this.expired,
        }),
      );
    }
    if (url.pathname === "/api/containers" && url.searchParams.has("errors_since")) {
      return this.countErrors(url, init!.signal!);
    }
    if (!this.up) {
      this.refused.push(url);
      if (this.proxy !== undefined) {
        return Promise.resolve(
          new Response("<html>Bad gateway</html>", { status: this.proxy }),
        );
      }
      return Promise.reject(new TypeError("Failed to fetch"));
    }
    if (this.silent) {
      this.refused.push(url);
      return new Promise<Response>((_, fail) => {
        init!.signal!.addEventListener("abort", () =>
          fail(init!.signal!.reason as Error),
        );
      });
    }
    // It ignores the abort signal on purpose, so that a late answer does arrive.
    return new Promise<Response>((resolve) => {
      this.asked.push({
        url,
        init: init!,
        signal: init!.signal!,
        reply: ({ status = 200, body, headers }) => {
          const { containers } = (body ?? {}) as { containers?: Container[] };
          if (url.pathname === "/api/containers" && containers) this.known = containers;
          resolve(new Response(JSON.stringify(body), { status, headers }));
        },
      });
    });
  };

  /** The n-th request for a path, once it was made. */
  async request(path: string, n = 0) {
    return vi.waitFor(() => {
      const found = this.asked.filter((a) => a.url.pathname === path)[n];
      if (!found) throw new Error(`no request ${n} for ${path}`);
      return found;
    });
  }

  count = (path: string) => this.asked.filter((a) => a.url.pathname === path).length;

  async containers(...list: [host: string, container: string][]) {
    const containers: Container[] = list.map(([host, container]) => ({
      host,
      container,
    }));
    (await this.request("/api/containers")).reply({ body: { containers } });
  }

  /** Answers the n-th lines request. The API gives the newest line first. */
  async lines(
    n: number,
    newestFirst: Line[],
    next: string | null = null,
    position = "run.1",
  ) {
    const request = await this.request("/api/lines", n);
    request.reply({ body: { lines: newestFirst, next, position } });
    return request;
  }

  /** The live streams that the page opened. The test says what comes out of them. */
  streams: FakeStream[] = [];
  /** The n-th stream, once the page opened it. */
  stream = (n = 0) =>
    vi.waitFor(() => {
      const found = this.streams[n];
      if (!found) throw new Error(`no stream ${n}`);
      return found;
    });
}

let lastId = 0;
/** A line that the hub stored after those made before it. */
export function line(text: string, more: Partial<Line> = {}): Line {
  const time = more.time ?? "2026-12-18T13:02:11.204000000Z";
  return {
    // As the hub writes it: nanoseconds since 1970, and the line's number.
    cursor: `${Date.parse(time)}000000.${++lastId}`,
    time,
    host: "vps-1",
    container: "shop-api",
    stream: "stdout",
    text,
    error: false,
    container_id: "9051ada16ab9",
    image: "ghcr.io/example/shop-api:1.8.2",
    compose_project: "shop",
    compose_service: "api",
    ...more,
  };
}

/** Only the splitter needs a size at all times: it does not work at 0. */
const sizeOf = (element: Element) =>
  element.matches("[data-slot=splitter]")
    ? new DOMRect(0, 0, 1170, 980)
    : new DOMRect(0, 0, 0, 0);

export let hub: FakeHub;
/** Tells the list that its size changed, as the browser does after layout. */
export let resized: () => void;
/** Makes the window wide enough for details beside the list, or not. */
export let setWide: (wide: boolean) => void;
/** Makes the window this wide, before or after the page is opened. */
export let setWidth: (width: number) => void;
export const open = (address = "/") => {
  history.replaceState(null, "", address);
  return render(() => <App />);
};
export const sidebar = () => screen.getByRole("navigation", { name: "Containers" });
export const entries = () =>
  within(sidebar())
    .queryAllByRole("link")
    .map((a) => a.textContent);
/** The text cells, top to bottom. */
export const texts = () =>
  [...document.querySelectorAll("tbody tr[data-line]")].map(
    (row) => row.querySelector("td:last-child")!.textContent,
  );
export const older = () => screen.queryByRole("button", { name: "Load older lines" });

beforeEach(() => {
  localStorage.clear();
  hub = new FakeHub();
  vi.stubGlobal("fetch", hub.fetch);
  // jsdom has no layout, so a test that needs sizes sets them by hand.
  const observers = new Set<() => void>();
  resized = () => observers.forEach((callback) => callback());
  vi.stubGlobal(
    "ResizeObserver",
    class {
      constructor(private callback: () => void) {}
      observe(element: Element) {
        // Ark UI's components watch elements too, but never a table.
        if (element instanceof HTMLTableElement) observers.add(this.callback);
      }
      unobserve() {}
      disconnect() {
        observers.delete(this.callback);
      }
    },
  );
  vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element,
  ) {
    return sizeOf(this);
  });
  // Nor has it media queries. The page only asks for a least width.
  let width = 1440;
  const queries: (EventTarget & { matches: boolean; least: number })[] = [];
  vi.stubGlobal("matchMedia", (text: string) => {
    const least = Number(/^\(min-width: (\d+)px\)$/.exec(text)![1]);
    const query = Object.assign(new EventTarget(), { matches: width >= least, least });
    queries.push(query);
    return query;
  });
  setWidth = (to) => {
    width = to;
    for (const query of queries) {
      if (query.matches === width >= query.least) continue;
      query.matches = width >= query.least;
      query.dispatchEvent(new Event("change"));
    }
  };
  setWide = (wide) => setWidth(wide ? 1440 : 1000);
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  vi.useRealTimers();
  localStorage.clear();
});

/** The requests for lines that have all these parameters. Null stands for "not sent". */
export const lineRequests = (wanted: Record<string, string | null> = {}) =>
  hub.asked.filter(
    ({ url }) =>
      url.pathname === "/api/lines" &&
      Object.entries(wanted).every(
        ([name, value]) => url.searchParams.get(name) === value,
      ),
  );
/** The n-th of them, once it was made. */
export const lineRequest = (wanted: Record<string, string | null>, n = 0) =>
  vi.waitFor(() => {
    const found = lineRequests(wanted)[n];
    if (!found) throw new Error(`no request ${n} for ${JSON.stringify(wanted)}`);
    return found;
  });

/** The rows of the list that hold a line, and one of them by its text. */
export const rows = () => [
  ...document.querySelectorAll<HTMLTableRowElement>("tr[data-line]"),
];
export const row = (text: string) => {
  const found = rows().find((r) => r.lastElementChild!.textContent === text);
  if (!found) throw new Error(`no line ${text}`);
  return found;
};

/**
 * Gives the list a height and every row its own, which jsdom leaves at 0. Call
 * `resized` after a change of height, as the browser would.
 */
export function layOut(
  list: HTMLElement,
  viewHeight: () => number,
  rowHeight: (row: Element) => number,
) {
  const all = () => [...list.querySelectorAll("tr")].filter((r) => !r.closest("thead"));
  const total = () => all().reduce((sum, r) => sum + rowHeight(r), 0);
  let top = 0;
  const clamp = (to: number) => Math.max(0, Math.min(to, total() - viewHeight()));
  Object.defineProperties(list, {
    clientHeight: { get: viewHeight },
    scrollHeight: { get: total },
    scrollTop: {
      get: () => clamp(top),
      set(to: number) {
        top = clamp(to);
      },
    },
  });
  vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element,
  ) {
    const row = this.closest("tr")!;
    const before = all().indexOf(row);
    if (before < 0) return sizeOf(this);
    const above = all().slice(0, before);
    const y = above.reduce((sum, r) => sum + rowHeight(r), 0) - list.scrollTop;
    // A line's time is 20 high, at the top of its row.
    return new DOMRect(0, y, 0, this === row ? rowHeight(row) : 20);
  });
}
