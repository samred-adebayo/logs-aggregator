import { cleanup, fireEvent, screen, within } from "@solidjs/testing-library";
import { beforeEach, describe, expect, test, vi } from "vite-plus/test";

import { hub, line, older, open, setWidth, sidebar } from "./test-page";

const KEY = "logs-aggregator.marks";
const HOUR = 3_600_000;
/** 18:32 here. The hour that is running began at 13:00 UTC. */
const NOW = Date.parse("2026-12-18T13:02:40.500Z");
const THIS_HOUR = Date.parse("2026-12-18T13:00:00Z");
const SHOP = "/?host=vps-1&container=shop-api";

/** What the hub counts for each container. One that is not here has 0 errors. */
let counts: Record<string, number | null>;
let hidden = false;

beforeEach(() => {
  counts = {};
  hidden = false;
  vi.spyOn(document, "hidden", "get").mockImplementation(() => hidden);
  vi.useFakeTimers({
    now: NOW,
    toFake: ["Date", "setInterval", "clearInterval", "setTimeout", "clearTimeout"],
  });
  hub.errors = (c) => (c.container in counts ? counts[c.container]! : 0);
});

const pass = (ms: number) => vi.advanceTimersByTimeAsync(ms);
/** Lets the answers that are there be read. */
const settle = async () => {
  for (let i = 0; i < 5; i++) await pass(1);
};
/** Waits until the counts were asked for n times in all, and answered. */
const checked = async (n: number) => {
  await vi.waitFor(() => expect(hub.counting.length).toBeGreaterThanOrEqual(n));
  await settle();
};
/** Lets the next check come. */
const check = async () => {
  const n = hub.counting.length;
  await pass(30_000);
  await checked(n + 1);
};

const link = (container: string) =>
  sidebar().querySelector<HTMLAnchorElement>(`a[title="${container}"]`)!;
/** The link with exactly this accessible name. */
const named = (name: string) => screen.queryByRole("link", { name });
/** What the list shows: the name, and the mark with its words. */
const shown = (container: string) => link(container).textContent;

/** Opens the page, and waits for the first check. */
async function start(address = "/", names = ["shop-api", "redis"]) {
  const before = hub.count("/api/containers");
  const asked = hub.counting.length;
  open(address);
  (await hub.request("/api/containers", before)).reply({
    body: { containers: names.map((container) => ({ host: "vps-1", container })) },
  });
  await checked(asked + 1);
}
/** Chooses a container, and waits for the check that follows. */
async function choose(container: string) {
  const n = hub.counting.length;
  fireEvent.click(link(container));
  await checked(n + 1);
}
/** Leaves the page, as far as the browser's storage is concerned. */
const reload = async (address = "/", names = ["shop-api", "redis"]) => {
  cleanup();
  await start(address, names);
};
const stored = () =>
  JSON.parse(localStorage.getItem(KEY)!) as {
    since: number;
    containers: Record<string, { count: number | null; mark: number; seen?: number }>;
  };
const entry = (container: string, host = "vps-1") =>
  stored().containers[JSON.stringify([host, container])];
/**
 * As a browser that was here 6 hours ago: the start is new enough to stay, so each
 * check is one request.
 */
const startedLately = () =>
  localStorage.setItem(
    KEY,
    JSON.stringify({ since: THIS_HOUR - 6 * HOUR, containers: {} }),
  );

describe.each([1440, 390])("marks at %i px", (width) => {
  beforeEach(() => setWidth(width));

  test("shows a mark with the count, said in words", async () => {
    counts["shop-api"] = 3;
    await start();
    expect(named("shop-api 3 new errors")).toBeTruthy();
    const pill = within(link("shop-api")).getByText("3");
    expect(pill.getAttribute("aria-hidden")).toBe("true");
    expect(pill.className).toContain("bg-destructive");
    expect(named("redis")).toBeTruthy();
  });

  test("shows a mark of one error in the singular", async () => {
    counts["shop-api"] = 1;
    await start();
    expect(named("shop-api 1 new error")).toBeTruthy();
  });

  test("shows a mark of 999+ above 999", async () => {
    counts["shop-api"] = 999;
    counts.redis = 1000;
    await start();
    expect(within(link("shop-api")).getByText("999")).toBeTruthy();
    expect(within(link("redis")).getByText("999+")).toBeTruthy();
    expect(named("redis 1000 new errors")).toBeTruthy();
  });

  test("not known yet: shows ? and the words, until a number comes", async () => {
    counts["shop-api"] = null;
    counts.redis = null;
    await start();
    expect(named("shop-api errors not known yet")).toBeTruthy();
    const pill = within(link("shop-api")).getByText("?");
    expect(pill.getAttribute("aria-hidden")).toBe("true");
    expect(pill.className).toContain("bg-tag");

    counts["shop-api"] = 0;
    counts.redis = 2;
    await check();
    expect(named("shop-api")).toBeTruthy();
    expect(shown("shop-api")).not.toContain("?");
    expect(named("redis 2 new errors")).toBeTruthy();

    counts["shop-api"] = 2;
    await check();
    expect(named("shop-api 2 new errors")).toBeTruthy();
  });

  test("not known yet, with an earlier count: the mark stays as it was", async () => {
    counts["shop-api"] = 3;
    await start();
    counts["shop-api"] = null;
    await check();
    expect(named("shop-api 3 new errors")).toBeTruthy();
    expect(shown("shop-api")).not.toContain("?");
    counts["shop-api"] = 5;
    await check();
    expect(named("shop-api 5 new errors")).toBeTruthy();
  });
});

describe("opened while not known", () => {
  test("with no earlier count: nothing from before is marked later", async () => {
    counts["shop-api"] = null;
    await start();
    await choose("shop-api");
    // It is still true that the errors are not known.
    expect(named("shop-api errors not known yet")).toBeTruthy();
    counts["shop-api"] = 5;
    await check();
    expect(named("shop-api")).toBeTruthy();
    expect(entry("shop-api")).toEqual({ count: 5, mark: 0 });
    counts["shop-api"] = 6;
    await check();
    expect(named("shop-api 1 new error")).toBeTruthy();
  });

  test("with an earlier count of 2: nothing from before is marked later", async () => {
    counts["shop-api"] = 2;
    await start();
    expect(named("shop-api 2 new errors")).toBeTruthy();
    counts["shop-api"] = null;
    await choose("shop-api");
    expect(named("shop-api")).toBeTruthy();
    counts["shop-api"] = 7;
    await check();
    expect(named("shop-api")).toBeTruthy();
    counts["shop-api"] = 8;
    await check();
    expect(named("shop-api 1 new error")).toBeTruthy();
  });

  test("with a reload between the opening and the number: no mark", async () => {
    counts["shop-api"] = null;
    await start();
    await choose("shop-api");
    // At the list, so that the reload does not open the container again.
    counts["shop-api"] = 5;
    cleanup();
    await start();
    expect(named("shop-api")).toBeTruthy();
    expect(entry("shop-api")).toEqual({ count: 5, mark: 0 });
  });

  test("and the start moves before the number comes: no mark", async () => {
    counts["shop-api"] = null;
    await start();
    await choose("shop-api");
    const { since } = stored();
    vi.setSystemTime(NOW + 13 * HOUR);
    counts["shop-api"] = 5;
    await check();
    expect(stored().since).toBeGreaterThan(since);
    expect(named("shop-api")).toBeTruthy();
    counts["shop-api"] = 6;
    await check();
    expect(named("shop-api 1 new error")).toBeTruthy();
  });

  test("with an older request held back: its number changes nothing", async () => {
    startedLately();
    counts["shop-api"] = null;
    await start();
    await choose("shop-api");
    // A check that is sent before the container is opened again.
    hub.hold = true;
    counts["shop-api"] = 4;
    await check();
    const older = hub.counting.at(-1)!;
    const asked = hub.counting.length;
    fireEvent.click(link("redis"));
    fireEvent.click(link("shop-api"));
    counts["shop-api"] = 5;
    expect(hub.counting).toHaveLength(asked);
    older.reply();
    await checked(asked + 1);
    expect(named("shop-api")).toBeTruthy();
    hub.counting.at(-1)!.reply();
    await settle();
    expect(entry("shop-api")).toEqual({ count: 5, mark: 0 });
    hub.hold = false;
    counts["shop-api"] = 6;
    await check();
    expect(named("shop-api 1 new error")).toBeTruthy();
  });

  test("with that older request sent by another tab: the same", async () => {
    startedLately();
    counts["shop-api"] = null;
    await start();
    hub.hold = true;
    counts["shop-api"] = 4;
    await check();
    const older = hub.counting.at(-1)!;
    const first = sidebar();
    // The other tab, opened at the container.
    counts["shop-api"] = 5;
    const before = hub.count("/api/containers");
    const asked = hub.counting.length;
    open(SHOP);
    (await hub.request("/api/containers", before)).reply({
      body: { containers: [{ host: "vps-1", container: "shop-api" }] },
    });
    await checked(asked + 1);
    older.reply();
    await settle();
    expect(within(first).getByRole("link", { name: "shop-api" })).toBeTruthy();
    expect(entry("shop-api")!.seen).toBeDefined();
    hub.counting.at(-1)!.reply();
    await settle();
    expect(entry("shop-api")).toEqual({ count: 5, mark: 0 });
  });
});

describe("opening a container", () => {
  test("clears its mark, also for the reload that follows", async () => {
    counts["shop-api"] = 3;
    counts.redis = 2;
    await start();
    fireEvent.click(link("shop-api"));
    // At once, before the hub has answered anything.
    expect(named("shop-api")).toBeTruthy();
    expect(entry("shop-api")!.mark).toBe(0);
    expect(entry("shop-api")!.seen).toBeDefined();
    await reload();
    expect(named("shop-api")).toBeTruthy();
    expect(named("redis 2 new errors")).toBeTruthy();
  });

  test("by a reload at its address clears its mark", async () => {
    counts["shop-api"] = 3;
    await start();
    await reload(SHOP);
    expect(named("shop-api")).toBeTruthy();
  });

  test("is followed by marks for the errors that are not shown", async () => {
    await start();
    await choose("shop-api");
    counts["shop-api"] = 2;
    await check();
    // It is open, but not followed: the page does not load its new lines.
    expect(named("shop-api 2 new errors")).toBeTruthy();
  });

  test("and choosing a range for it clears its mark", async () => {
    await start(SHOP);
    counts["shop-api"] = 2;
    await check();
    expect(named("shop-api 2 new errors")).toBeTruthy();
    const n = hub.counting.length;
    fireEvent.click(screen.getByRole("radio", { name: "15 min" }));
    await checked(n + 1);
    expect(named("shop-api")).toBeTruthy();
  });

  test("and following it keeps it clear until it is left", async () => {
    await start(SHOP);
    await hub.lines(0, [line("a")]);
    await screen.findByText("a");
    counts["shop-api"] = 2;
    await check();
    expect(named("shop-api 2 new errors")).toBeTruthy();
    const n = hub.counting.length;
    fireEvent.click(screen.getByRole("switch"));
    expect(named("shop-api")).toBeTruthy();
    await checked(n + 1);
    const stream = await hub.stream();
    stream.ready();
    counts["shop-api"] = 5;
    await check();
    expect(named("shop-api")).toBeTruthy();
    // Errors that came after the last check were shown too.
    counts["shop-api"] = 6;
    await choose("redis");
    expect(named("shop-api")).toBeTruthy();
    counts["shop-api"] = 7;
    await check();
    expect(named("shop-api 1 new error")).toBeTruthy();
  });

  test("and switching Go live off counts what was shown as seen", async () => {
    await start(SHOP);
    await hub.lines(0, [line("a")]);
    await screen.findByText("a");
    const n = hub.counting.length;
    fireEvent.click(screen.getByRole("switch"));
    await checked(n + 1);
    counts["shop-api"] = 4;
    fireEvent.click(screen.getByRole("switch"));
    await checked(n + 2);
    expect(named("shop-api")).toBeTruthy();
    counts["shop-api"] = 5;
    await check();
    expect(named("shop-api 1 new error")).toBeTruthy();
  });

  test("while an older check is held back stays clear, and asks again", async () => {
    counts["shop-api"] = 1;
    await start();
    hub.hold = true;
    counts["shop-api"] = 3;
    await check();
    const older = hub.counting.at(-1)!;
    const asked = hub.counting.length;
    fireEvent.click(link("shop-api"));
    expect(named("shop-api")).toBeTruthy();
    // One check at a time.
    expect(hub.counting).toHaveLength(asked);
    older.reply();
    await checked(asked + 1);
    expect(named("shop-api")).toBeTruthy();
    hub.counting.at(-1)!.reply();
    await settle();
    expect(named("shop-api")).toBeTruthy();
    expect(entry("shop-api")).toEqual({ count: 3, mark: 0 });
  });

  test("keeps containers of one name on two hosts apart", async () => {
    hub.errors = (c) => (c.host === "vps-1" ? 2 : c.host === "vps-2" ? 3 : 4);
    open("/");
    await hub.containers(["vps-1", "web"], ["vps-2", "web"], ["", "web"]);
    await checked(1);
    const marks = () =>
      within(sidebar())
        .getAllByRole("link")
        .map((a) => a.textContent);
    expect(marks()).toEqual([
      "web2 2 new errors",
      "web3 3 new errors",
      "web4 4 new errors",
    ]);
    fireEvent.click(within(sidebar()).getAllByRole("link")[2]!);
    await settle();
    expect(marks()).toEqual(["web2 2 new errors", "web3 3 new errors", "web"]);
  });

  test.each(["__proto__", 'say "hi"', "constructor"])(
    "works for a container named %s",
    async (name) => {
      counts = Object.fromEntries([[name, 2]]);
      hub.errors = () => 2;
      open("/");
      await hub.containers(["vps-1", name]);
      await checked(1);
      const only = () => within(sidebar()).getByRole("link");
      expect(only().textContent).toBe(`${name}2 2 new errors`);
      fireEvent.click(only());
      await settle();
      expect(only().textContent).toBe(name);
    },
  );
});

describe("the check for errors", () => {
  test("marks the last 24 hours on a first visit", async () => {
    hub.errors = (_, since) => (since === THIS_HOUR - 24 * HOUR ? 7 : 1);
    await start();
    expect(named("shop-api 7 new errors")).toBeTruthy();
    // That start is old already, so it is moved at once.
    expect(hub.counting.map((c) => c.since)).toEqual([
      THIS_HOUR - 6 * HOUR,
      THIS_HOUR - 24 * HOUR,
    ]);
    expect(stored().since).toBe(THIS_HOUR - 6 * HOUR);
  });

  test("comes every 30 seconds, and a mark appears and grows", async () => {
    await start();
    expect(named("shop-api")).toBeTruthy();
    const n = hub.counting.length;
    await pass(29_000);
    expect(hub.counting).toHaveLength(n);
    counts["shop-api"] = 1;
    await pass(1_000);
    await settle();
    expect(named("shop-api 1 new error")).toBeTruthy();
    counts["shop-api"] = 4;
    await pass(30_000);
    await settle();
    expect(named("shop-api 4 new errors")).toBeTruthy();
  });

  test("comes at once when a container is left for the list", async () => {
    setWidth(390);
    await start();
    await choose("shop-api");
    const n = hub.counting.length;
    fireEvent.click(screen.getByRole("link", { name: "Back to containers" }));
    await checked(n + 1);
    expect(link("shop-api")).toBeTruthy();
  });

  test("asks nothing while the tab is hidden, and at once when it is back", async () => {
    await start();
    hidden = true;
    document.dispatchEvent(new Event("visibilitychange"));
    const n = hub.counting.length;
    counts["shop-api"] = 1;
    await pass(120_000);
    expect(hub.counting).toHaveLength(n);
    hidden = false;
    document.dispatchEvent(new Event("visibilitychange"));
    await settle();
    expect(hub.counting).toHaveLength(n + 1);
    expect(named("shop-api 1 new error")).toBeTruthy();
  });

  test("asks nothing while the login shows, and again after it", async () => {
    hub.password = true;
    await start();
    await choose("shop-api");
    hub.loggedIn = false;
    hub.expired = true;
    (await hub.request("/api/lines", 0)).reply({ status: 401, body: { error: "no" } });
    await vi.waitFor(() => expect(screen.getByLabelText("Password")).toBeTruthy());
    const n = hub.counting.length;
    await pass(120_000);
    expect(hub.counting).toHaveLength(n);
    const field = screen.getByLabelText<HTMLInputElement>("Password");
    fireEvent.input(field, { target: { value: "made-up for tests" } });
    fireEvent.submit(field.form!);
    hub.loggedIn = true;
    (await hub.request("/api/login")).reply({ body: { logged_in: true } });
    await checked(n + 1);
  });

  test("asks nothing while the connection is lost", async () => {
    await start(SHOP);
    await hub.lines(0, [line("a")], "1.1");
    await screen.findByText("a");
    hub.up = false;
    fireEvent.click(older()!);
    await vi.waitFor(() =>
      expect(document.querySelector("[data-slot=connection-banner]")).toBeTruthy(),
    );
    const n = hub.counting.length;
    await pass(90_000);
    expect(hub.counting).toHaveLength(n);
  });

  test("goes on while a request only waits for a connection", async () => {
    startedLately();
    await start(SHOP);
    await hub.lines(0, [line("a")], "1.1");
    await screen.findByText("a");
    fireEvent.click(screen.getByRole("switch"));
    const stream = await hub.stream();
    stream.ready();
    await vi.waitFor(() => expect(screen.getByRole("switch").textContent).toBe("Live"));
    await settle();
    hub.silent = true;
    fireEvent.click(older()!);
    const n = hub.counting.length;
    for (let i = 0; i < 4; i++) {
      await pass(15_000);
      stream.say("beat", { position: "run.1" });
    }
    expect(hub.counting).toHaveLength(n + 2);
    expect(document.querySelector("[data-slot=connection-banner]")).toBeNull();
    hub.silent = false;
    counts.redis = 2;
    await pass(30_000);
    await settle();
    expect(named("redis 2 new errors")).toBeTruthy();
  });

  test("that fails shows nothing, and the next one makes up for it", async () => {
    counts["shop-api"] = 1;
    await start();
    hub.hold = true;
    await check();
    hub.counting.at(-1)!.reply({ status: 500, body: { error: "internal error" } });
    await settle();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByText("internal error")).toBeNull();
    expect(named("shop-api 1 new error")).toBeTruthy();
    hub.hold = false;
    hub.up = false;
    await check();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(document.querySelector("[data-slot=connection-banner]")).toBeNull();
    hub.up = true;
    counts["shop-api"] = 2;
    await check();
    expect(named("shop-api 2 new errors")).toBeTruthy();
  });

  test("is one request, however many containers there are", async () => {
    const names = Array.from({ length: 30 }, (_, i) => `service-${i}`);
    hub.errors = () => 1;
    await start("/", names);
    // The first visit moves the start, with two requests.
    expect(hub.counting).toHaveLength(2);
    await pass(30_000);
    await settle();
    expect(hub.counting).toHaveLength(3);
    await pass(30_000);
    await settle();
    expect(hub.counting).toHaveLength(4);
    await choose("service-7");
    expect(hub.counting).toHaveLength(5);
    expect(hub.count("/api/containers")).toBe(1);
  });

  test("adds only the growth after a count that fell", async () => {
    counts["shop-api"] = 5;
    await start();
    counts["shop-api"] = 3;
    await check();
    expect(named("shop-api 5 new errors")).toBeTruthy();
    counts["shop-api"] = 4;
    await check();
    expect(named("shop-api 6 new errors")).toBeTruthy();
  });

  test("shows the marks again after a reload", async () => {
    counts["shop-api"] = 3;
    await start();
    cleanup();
    hub.hold = true;
    const before = hub.count("/api/containers");
    open("/");
    (await hub.request("/api/containers", before)).reply({
      body: { containers: [{ host: "vps-1", container: "shop-api" }] },
    });
    await settle();
    // From what the browser remembers, before the hub has counted anything.
    expect(named("shop-api 3 new errors")).toBeTruthy();
  });

  test.each([
    "{nonsense",
    "null",
    "[]",
    '{"since":"yesterday","containers":{}}',
    `{"since":${NOW - HOUR},"containers":{"[\\"vps-1\\",\\"shop-api\\"]":{"count":"9"}}}`,
  ])("starts again from what it can't read: %s", async (text) => {
    localStorage.setItem(KEY, text);
    counts["shop-api"] = 2;
    await start();
    expect(named("shop-api 2 new errors")).toBeTruthy();
  });

  test("works when the browser's storage throws", async () => {
    const refuse = () => {
      throw new DOMException("The operation is insecure.", "SecurityError");
    };
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(refuse);
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(refuse);
    counts["shop-api"] = 2;
    await start();
    expect(named("shop-api 2 new errors")).toBeTruthy();
    await choose("shop-api");
    expect(named("shop-api")).toBeTruthy();
    counts["shop-api"] = 3;
    await check();
    expect(named("shop-api 1 new error")).toBeTruthy();
  });

  test("works when the browser's storage is full", async () => {
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new DOMException("Full.", "QuotaExceededError");
    });
    counts["shop-api"] = 2;
    await start();
    counts["shop-api"] = 3;
    await check();
    expect(named("shop-api 3 new errors")).toBeTruthy();
  });

  test("shows what another tab saved", async () => {
    counts["shop-api"] = 3;
    await start();
    const state = stored();
    state.containers[JSON.stringify(["vps-1", "shop-api"])]!.mark = 0;
    localStorage.setItem(KEY, JSON.stringify(state));
    window.dispatchEvent(new StorageEvent("storage", { key: KEY }));
    expect(named("shop-api")).toBeTruthy();
  });
});

describe("the start of the counts", () => {
  /** The times at which each container logged an error. */
  let logged: Record<string, number[]>;
  beforeEach(() => {
    logged = { "shop-api": [], redis: [] };
    hub.errors = (c, since) => logged[c.container]!.filter((t) => t >= since).length;
  });
  const sinces = (from: number) => hub.counting.slice(from).map((c) => c.since);

  test("moves after more than 12 hours, and the marks stay", async () => {
    logged["shop-api"] = [NOW - 20 * HOUR, NOW - HOUR];
    await start();
    expect(sinces(0)).toEqual([THIS_HOUR - 6 * HOUR, THIS_HOUR - 24 * HOUR]);
    expect(stored().since).toBe(THIS_HOUR - 6 * HOUR);
    expect(named("shop-api 2 new errors")).toBeTruthy();

    // Exactly 12 hours before the current hour.
    vi.setSystemTime(THIS_HOUR + 6 * HOUR + 60_000);
    let n = hub.counting.length;
    await check();
    expect(sinces(n)).toEqual([THIS_HOUR - 6 * HOUR]);

    // 13 hours before it.
    vi.setSystemTime(THIS_HOUR + 7 * HOUR + 60_000);
    logged["shop-api"].push(THIS_HOUR + 7 * HOUR);
    n = hub.counting.length;
    await check();
    await settle();
    expect(sinces(n)).toEqual([THIS_HOUR + HOUR, THIS_HOUR - 6 * HOUR]);
    expect(stored().since).toBe(THIS_HOUR + HOUR);
    expect(named("shop-api 3 new errors")).toBeTruthy();

    logged["shop-api"].push(THIS_HOUR + 7 * HOUR + 90_000);
    await check();
    expect(named("shop-api 4 new errors")).toBeTruthy();
  });

  test("stays while a count since the new start is not known", async () => {
    logged["shop-api"] = [NOW - HOUR];
    hub.errors = (c, since) =>
      since > THIS_HOUR - 12 * HOUR && c.container === "redis"
        ? null
        : logged[c.container]!.filter((t) => t >= since).length;
    await start();
    expect(stored().since).toBe(THIS_HOUR - 24 * HOUR);
    expect(named("shop-api 1 new error")).toBeTruthy();
    logged["shop-api"].push(NOW);
    await check();
    expect(stored().since).toBe(THIS_HOUR - 24 * HOUR);
    expect(named("shop-api 2 new errors")).toBeTruthy();
  });

  /** After 3 days the hub no longer knows the counts since the old start. */
  async function threeDaysLater(day: (container: string) => boolean) {
    logged["shop-api"] = [NOW - HOUR];
    await start();
    const later = NOW + 72 * HOUR;
    vi.setSystemTime(later);
    logged["shop-api"] = [1, 2, 3, 4].map((i) => later - i * HOUR);
    const dayAgo = THIS_HOUR + 48 * HOUR;
    hub.errors = (c, since) =>
      since < dayAgo || (since === dayAgo && !day(c.container))
        ? null
        : logged[c.container]!.filter((t) => t >= since).length;
    const n = hub.counting.length;
    await check();
    await settle();
    return { asked: sinces(n), dayAgo };
  }

  test("after 3 days the mark is the count of the last 24 hours", async () => {
    const { asked, dayAgo } = await threeDaysLater(() => true);
    expect(asked).toEqual([dayAgo + 18 * HOUR, THIS_HOUR - 6 * HOUR, dayAgo]);
    expect(named("shop-api 4 new errors")).toBeTruthy();
    expect(stored().since).toBe(dayAgo + 18 * HOUR);
  });

  test("stays when the last 24 hours are not known either", async () => {
    const { asked } = await threeDaysLater(() => false);
    expect(asked).toHaveLength(3);
    expect(named("shop-api 1 new error")).toBeTruthy();
    expect(stored().since).toBe(THIS_HOUR - 6 * HOUR);
  });

  test("gives an opened container no mark from the last 24 hours", async () => {
    hub.errors = () => null;
    await start();
    await choose("shop-api");
    const later = NOW + 72 * HOUR;
    vi.setSystemTime(later);
    hub.errors = (_, since) => (since < later - 30 * HOUR ? null : 4);
    await check();
    await settle();
    expect(named("shop-api")).toBeTruthy();
    expect(named("redis 4 new errors")).toBeTruthy();
    expect(entry("shop-api")).toEqual({ count: 4, mark: 0 });
  });

  test("moved by another tab, the answer on its way is dropped", async () => {
    logged["shop-api"] = [NOW - HOUR];
    await start();
    hub.hold = true;
    logged["shop-api"].push(NOW);
    await check();
    const other = { ...stored(), since: THIS_HOUR - 2 * HOUR };
    localStorage.setItem(KEY, JSON.stringify(other));
    hub.counting.at(-1)!.reply();
    await settle();
    expect(stored()).toEqual(other);
    expect(named("shop-api 1 new error")).toBeTruthy();
  });
});

describe("the list", () => {
  const containers = (...names: string[]) =>
    names.map((container) => ({ host: "vps-1", container }));

  test("takes a new container in, and a focused link keeps the focus", async () => {
    await start();
    const redis = link("redis");
    redis.focus();
    hub.listed = containers("api-new", "redis", "shop-api");
    counts["api-new"] = 2;
    await check();
    expect(named("api-new 2 new errors")).toBeTruthy();
    expect(link("redis")).toBe(redis);
    expect(document.activeElement).toBe(redis);
    // No other request was needed for it.
    expect(hub.count("/api/containers")).toBe(1);
  });

  test("drops one that the hub no longer has, with its mark", async () => {
    counts.redis = 2;
    await start();
    hub.listed = containers("shop-api");
    await check();
    expect(link("redis")).toBeNull();
    expect(entry("redis")).toBeUndefined();
  });

  test("is not emptied by an empty answer", async () => {
    await start();
    hub.listed = [];
    await check();
    expect(link("shop-api")).toBeTruthy();
    expect(screen.queryByText("No containers yet")).toBeNull();
  });
});
