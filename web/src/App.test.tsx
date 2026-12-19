import { cleanup, fireEvent, render, screen, within } from "@solidjs/testing-library";
import { afterEach, beforeEach, describe, expect, test, vi } from "vite-plus/test";

import type { Container, Line } from "./api";
import { App } from "./App";

type Reply = { status?: number; body: unknown };

/** A hub whose every answer the test gives by hand. */
class FakeHub {
  asked: { url: URL; signal: AbortSignal; reply: (r: Reply) => void }[] = [];

  fetch = (input: string, init?: RequestInit) =>
    // It ignores the abort signal on purpose, so that a late answer does arrive.
    new Promise<Response>((resolve) => {
      this.asked.push({
        url: new URL(input, "http://hub"),
        signal: init!.signal!,
        reply: ({ status = 200, body }) =>
          resolve(new Response(JSON.stringify(body), { status })),
      });
    });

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
  async lines(n: number, newestFirst: Line[], next: string | null = null) {
    const request = await this.request("/api/lines", n);
    request.reply({ body: { lines: newestFirst, next } });
    return request;
  }
}

function line(text: string, more: Partial<Line> = {}): Line {
  return {
    time: "2026-12-18T13:02:11.204000000Z",
    host: "vps-1",
    container: "shop-api",
    stream: "stdout",
    text,
    container_id: "9051ada16ab9",
    image: "ghcr.io/example/shop-api:1.8.2",
    compose_project: "shop",
    compose_service: "api",
    ...more,
  };
}

let hub: FakeHub;
/** Tells the list that its size changed, as the browser does after layout. */
let resized: () => void;
const open = (address = "/") => {
  history.replaceState(null, "", address);
  return render(() => <App />);
};
const sidebar = () => screen.getByRole("navigation", { name: "Containers" });
const entries = () =>
  within(sidebar())
    .queryAllByRole("link")
    .map((a) => a.textContent);
/** The text cells, top to bottom. */
const texts = () =>
  [...document.querySelectorAll("tbody tr[data-line]")].map(
    (row) => row.querySelector("td:last-child")!.textContent,
  );
const older = () => screen.queryByRole("button", { name: "Load older lines" });

beforeEach(() => {
  hub = new FakeHub();
  vi.stubGlobal("fetch", hub.fetch);
  // jsdom has no layout, so a test that needs sizes sets them by hand.
  vi.stubGlobal(
    "ResizeObserver",
    class {
      constructor(callback: () => void) {
        resized = callback;
      }
      observe() {}
      disconnect() {}
    },
  );
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("containers", () => {
  test("the same name on two hosts is two entries", async () => {
    open();
    await hub.containers(["vps-1", "web"], ["vps-2", "web"]);
    expect(await screen.findByText("vps-1")).toBeTruthy();
    expect(screen.getByText("vps-2")).toBeTruthy();
    expect(entries()).toEqual(["web", "web"]);

    const second = within(screen.getByRole("group", { name: "vps-2" }));
    fireEvent.click(second.getByRole("link", { name: "web" }));
    const { url } = await hub.request("/api/lines");
    expect(url.searchParams.get("host")).toBe("vps-2");
    expect(url.searchParams.get("container")).toBe("web");
    expect(
      within(sidebar())
        .getAllByRole("link")
        .map((a) => a.getAttribute("aria-current")),
    ).toEqual([null, "page"]);
  });

  test("the search filters the list and its count", async () => {
    open();
    await hub.containers(["vps-1", "shop-api"], ["vps-1", "redis"], ["vps-1", "shop-db"]);
    expect(await screen.findByText("3 containers")).toBeTruthy();
    const find = screen.getByRole("textbox", { name: "Find a container" });
    fireEvent.input(find, { target: { value: " SHOP " } });
    expect(entries()).toEqual(["shop-api", "shop-db"]);
    expect(screen.getByText("2 containers")).toBeTruthy();
    fireEvent.input(find, { target: { value: "red" } });
    expect(screen.getByText("1 container")).toBeTruthy();
    fireEvent.input(find, { target: { value: "nope" } });
    expect(entries()).toEqual([]);
    expect(screen.getByText("No container has that name.")).toBeTruthy();
  });

  test("the keyboard shortcut goes to the search", async () => {
    open();
    await hub.containers(["vps-1", "web"]);
    fireEvent.keyDown(document.body, { key: "k", metaKey: true });
    expect(document.activeElement).toBe(
      screen.getByRole("textbox", { name: "Find a container" }),
    );
  });

  test("an empty list says so", async () => {
    open();
    await hub.containers();
    expect(await screen.findByText("No logs yet")).toBeTruthy();
    expect(screen.getByText("No containers yet")).toBeTruthy();
  });

  test("a failed call says so, and can be tried again", async () => {
    open();
    (await hub.request("/api/containers")).reply({
      status: 500,
      body: { error: "internal error" },
    });
    expect((await screen.findByRole("alert")).textContent).toContain("internal error");
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    (await hub.request("/api/containers", 1)).reply({
      body: { containers: [{ host: "vps-1", container: "web" }] },
    });
    await vi.waitFor(() => expect(entries()).toEqual(["web"]));
    expect(screen.queryByRole("alert")).toBeNull();
  });

  test("lines with no host name are one entry, shown from every host", async () => {
    open();
    await hub.containers(["", "web"], ["vps-1", "web"]);
    const group = within(await screen.findByRole("group", { name: "No host name" }));
    fireEvent.click(group.getByRole("link", { name: "web" }));
    const { url } = await hub.request("/api/lines");
    expect(url.searchParams.has("host")).toBe(false);
    expect(screen.getByText(/lines from every host/)).toBeTruthy();
  });
});

describe("lines", () => {
  test("are shown oldest to newest, with time, stream and text", async () => {
    open("/?host=vps-1&container=shop-api");
    await hub.lines(0, [
      line("third", { time: "2026-12-18T13:02:13.020000000Z" }),
      line("second", { time: "2026-12-18T13:02:12.871999999Z", stream: "stderr" }),
      line("first"),
    ]);
    await screen.findByText("first");
    const rows = [...document.querySelectorAll("tbody tr[data-line]")].map((row) =>
      [...row.querySelectorAll("td")].map((cell) => cell.textContent),
    );
    expect(rows).toEqual([
      ["18:32:11.204", "stdout", "first"],
      ["18:32:12.871", "stderr", "second"],
      ["18:32:13.020", "stdout", "third"],
    ]);
    expect(screen.getByText("3 lines, oldest first")).toBeTruthy();
    expect(screen.getByText("Times are local (UTC+5:30)")).toBeTruthy();
    expect(screen.getByText("ghcr.io/example/shop-api:1.8.2")).toBeTruthy();
    // The exact time stays readable: it is the only place with the date.
    expect(screen.getByText("18:32:11.204").title).toBe("2026-12-18T13:02:11.204000000Z");
  });

  test("an empty line still takes a row", async () => {
    open("/?host=vps-1&container=shop-api");
    await hub.lines(0, [line("after"), line(""), line("  before")]);
    await screen.findByText("after");
    expect(texts()).toEqual(["  before", "", "after"]);
  });

  test("HTML in a line is shown as text", async () => {
    const script = "<script>alert(1)</script>";
    const image = "<img src=x onerror=alert(1)>";
    open("/?host=vps-1&container=shop-api");
    await hub.lines(0, [line(image), line(script)]);
    await screen.findByText(script);
    expect(texts()).toEqual([script, image]);
    expect(document.body.querySelector("script, img")).toBeNull();
  });

  test("the list stays at the newest line until the reader scrolls up", async () => {
    open("/?host=vps-1&container=shop-api");
    await hub.lines(0, [line("newest")]);
    const list = await screen.findByRole("region", { name: "Lines" });
    let height = 1000;
    let top = 0;
    Object.defineProperties(list, {
      clientHeight: { get: () => 400 },
      scrollHeight: { get: () => height },
      scrollTop: {
        get: () => top,
        set(to) {
          top = Math.min(to, height - 400);
        },
      },
    });
    resized();
    expect(top).toBe(600);

    // A font arrives and the list grows before the browser reports that scroll.
    height = 1100;
    fireEvent.scroll(list);
    resized();
    expect(top).toBe(700);
    fireEvent.scroll(list);

    list.scrollTop = 300;
    fireEvent.scroll(list);
    height = 1200;
    resized();
    expect(top).toBe(300);

    list.scrollTop = 800;
    fireEvent.scroll(list);
    height = 1300;
    resized();
    expect(top).toBe(900);
  });

  test("a container with no lines says so", async () => {
    open("/?host=vps-1&container=gone");
    await hub.lines(0, []);
    expect(await screen.findByText("No lines")).toBeTruthy();
  });

  test("a failed call says so, and can be tried again", async () => {
    open("/?host=vps-1&container=shop-api");
    (await hub.request("/api/lines")).reply({
      status: 500,
      body: { error: "internal error" },
    });
    expect((await screen.findByRole("alert")).textContent).toContain("internal error");
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    await hub.lines(1, [line("here")]);
    expect(await screen.findByText("here")).toBeTruthy();
    expect(screen.queryByRole("alert")).toBeNull();
  });
});

describe("load older", () => {
  test("uses next as given, puts the older lines above, and goes away at the end", async () => {
    open("/?host=vps-1&container=shop-api");
    await hub.lines(0, [line("d"), line("c")], "1796565600000000001.42");
    await screen.findByText("d");
    fireEvent.click(older()!);
    const { url } = await hub.lines(1, [line("b"), line("a")], null);
    expect(Object.fromEntries(url.searchParams)).toEqual({
      host: "vps-1",
      container: "shop-api",
      order: "newest",
      limit: "500",
      cursor: "1796565600000000001.42",
    });
    await screen.findByText("a");
    expect(texts()).toEqual(["a", "b", "c", "d"]);
    expect(screen.getByText("4 lines, oldest first")).toBeTruthy();
    expect(older()).toBeNull();
  });

  test("keeps the lines in view where they were", async () => {
    open("/?host=vps-1&container=shop-api");
    await hub.lines(0, [line("d"), line("c")], "1.1");
    const list = await screen.findByRole("region", { name: "Lines" });
    // Each line is 500 high, so the list grows when older lines arrive.
    const height = () => texts().length * 500;
    let top = 0;
    Object.defineProperties(list, {
      clientHeight: { get: () => 400 },
      scrollHeight: { get: height },
      scrollTop: {
        get: () => top,
        set(to) {
          top = Math.max(0, Math.min(to, height() - 400));
        },
      },
    });
    resized();
    expect(top).toBe(600);
    fireEvent.scroll(list);

    // The reader scrolls up to the button; line "c" starts 100 above the view.
    list.scrollTop = 100;
    fireEvent.scroll(list);
    fireEvent.click(older()!);
    await hub.lines(1, [line("b"), line("a")], "1.0");
    await screen.findByText("a");
    resized();
    // Two lines came in above, so the same place is 1000 further down.
    expect(top).toBe(1100);
  });

  test("is not offered when there is nothing older", async () => {
    open("/?host=vps-1&container=shop-api");
    await hub.lines(0, [line("only")]);
    await screen.findByText("only");
    expect(older()).toBeNull();
  });

  test("copes with an empty last page", async () => {
    open("/?host=vps-1&container=shop-api");
    await hub.lines(0, [line("only")], "1.1");
    await screen.findByText("only");
    fireEvent.click(older()!);
    await hub.lines(1, []);
    await vi.waitFor(() => expect(older()).toBeNull());
    expect(texts()).toEqual(["only"]);
    expect(screen.queryByRole("alert")).toBeNull();
  });

  test("a second click while it loads asks only once", async () => {
    open("/?host=vps-1&container=shop-api");
    await hub.lines(0, [line("b")], "1.1");
    await screen.findByText("b");
    const button = older()!;
    fireEvent.click(button);
    fireEvent.click(button);
    await hub.lines(1, [line("a")]);
    await screen.findByText("a");
    expect(texts()).toEqual(["a", "b"]);
    expect(hub.count("/api/lines")).toBe(2);
  });

  test("a failed call keeps the lines, and can be tried again", async () => {
    open("/?host=vps-1&container=shop-api");
    await hub.lines(0, [line("b")], "1.1");
    await screen.findByText("b");
    fireEvent.click(older()!);
    (await hub.request("/api/lines", 1)).reply({
      status: 500,
      body: { error: "internal error" },
    });
    expect((await screen.findByRole("alert")).textContent).toContain("internal error");
    expect(texts()).toEqual(["b"]);
    fireEvent.click(older()!);
    const { url } = await hub.lines(2, [line("a")]);
    expect(url.searchParams.get("cursor")).toBe("1.1");
    await screen.findByText("a");
    expect(texts()).toEqual(["a", "b"]);
    expect(screen.queryByRole("alert")).toBeNull();
  });
});

describe("switching", () => {
  test("a late answer for the previous container is ignored", async () => {
    open();
    await hub.containers(["vps-1", "slow"], ["vps-1", "quick"]);
    fireEvent.click(await screen.findByRole("link", { name: "slow" }));
    await hub.request("/api/lines", 0);
    fireEvent.click(screen.getByRole("link", { name: "quick" }));
    await hub.lines(1, [line("from quick")]);
    await screen.findByText("from quick");
    const late = await hub.lines(0, [line("from slow")], "1.1");
    expect(late.signal.aborted).toBe(true);
    await new Promise((done) => setTimeout(done, 20));
    expect(texts()).toEqual(["from quick"]);
    expect(older()).toBeNull();
    expect(screen.getByRole("heading", { name: "quick" })).toBeTruthy();
  });

  test("a late answer for older lines is ignored too", async () => {
    open();
    await hub.containers(["vps-1", "slow"], ["vps-1", "quick"]);
    fireEvent.click(await screen.findByRole("link", { name: "slow" }));
    await hub.lines(0, [line("slow, new")], "1.1");
    await screen.findByText("slow, new");
    fireEvent.click(older()!);
    await hub.request("/api/lines", 1);
    fireEvent.click(screen.getByRole("link", { name: "quick" }));
    await hub.lines(2, [line("from quick")]);
    await screen.findByText("from quick");
    await hub.lines(1, [line("slow, old")]);
    await new Promise((done) => setTimeout(done, 20));
    expect(texts()).toEqual(["from quick"]);
  });
});

describe("address", () => {
  test("choosing a container puts it in the address", async () => {
    open();
    await hub.containers(["vps-1", "a&b c"]);
    expect(await screen.findByText("Choose a container")).toBeTruthy();
    fireEvent.click(screen.getByRole("link", { name: "a&b c" }));
    const query = new URLSearchParams(location.search);
    expect([query.get("host"), query.get("container")]).toEqual(["vps-1", "a&b c"]);
  });

  test("a reload keeps the chosen container", async () => {
    open("/?host=vps-2&container=web");
    const { url } = await hub.request("/api/lines");
    expect(url.searchParams.get("host")).toBe("vps-2");
    await hub.containers(["vps-1", "web"], ["vps-2", "web"]);
    await screen.findByText("vps-2");
    const current = within(sidebar())
      .getAllByRole("link")
      .filter((a) => a.getAttribute("aria-current"));
    expect(current.map((a) => a.getAttribute("href"))).toEqual([
      "/?host=vps-2&container=web",
    ]);
  });

  test("Back returns to the previous container, then to none", async () => {
    open();
    await hub.containers(["vps-1", "one"], ["vps-1", "two"]);
    fireEvent.click(await screen.findByRole("link", { name: "one" }));
    fireEvent.click(screen.getByRole("link", { name: "two" }));
    expect(screen.getByRole("heading", { name: "two" })).toBeTruthy();
    history.back();
    expect(await screen.findByRole("heading", { name: "one" })).toBeTruthy();
    history.back();
    expect(await screen.findByText("Choose a container")).toBeTruthy();
  });

  test("a click with Cmd or Ctrl is left to the browser", async () => {
    open();
    await hub.containers(["vps-1", "web"]);
    const link = await screen.findByRole("link", { name: "web" });
    const click = new MouseEvent("click", {
      bubbles: true,
      cancelable: true,
      metaKey: true,
    });
    // jsdom cannot open a tab; stop it after the page had its chance.
    const prevented = vi.fn();
    const stop = (event: Event) => {
      prevented(event.defaultPrevented);
      event.preventDefault();
    };
    window.addEventListener("click", stop);
    link.dispatchEvent(click);
    window.removeEventListener("click", stop);
    expect(prevented).toHaveBeenCalledWith(false);
    expect(location.search).toBe("");
  });
});
