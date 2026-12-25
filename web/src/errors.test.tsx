import { cleanup, fireEvent, screen, waitFor, within } from "@solidjs/testing-library";
import { beforeEach, describe, expect, test, vi } from "vite-plus/test";

import type { Line } from "./api";
import {
  hub,
  line,
  lineRequest,
  lineRequests,
  older,
  open,
  rows,
  setWidth,
} from "./test-page";

const SHOP = "/?host=vps-1&container=shop-api";
const ERRORS = `${SHOP}&errors=only`;
const BAR = "shadow-[inset_3px_0_0_var(--destructive)]";

beforeEach(() => {
  vi.useFakeTimers({
    now: Date.parse("2026-12-18T13:02:40.500Z"),
    toFake: ["Date", "setInterval", "clearInterval", "setTimeout", "clearTimeout"],
  });
});

const pass = (ms: number) => vi.advanceTimersByTimeAsync(ms);
const drawn = () => pass(200);
const theSwitch = () =>
  screen.getByRole<HTMLInputElement>("checkbox", { name: "Only errors" });
/** Ark UI applies a click a moment later, so this waits for it. */
const toggle = async () => {
  const to = !theSwitch().checked;
  fireEvent.click(theSwitch());
  await vi.waitFor(() => expect(theSwitch().checked).toBe(to));
};
const radio = async (name: string) => {
  const found = screen.getByRole<HTMLInputElement>("radio", { name });
  fireEvent.click(found);
  await vi.waitFor(() => expect(found.checked).toBe(true));
};

/** A time on the day of the tests, such as at("12:30"). */
const at = (time: string) => `2026-12-18T${time}:00.000000000Z`;
const failed = (text: string, time = "13:00", more: Partial<Line> = {}) =>
  line(text, { time: at(time), error: true, ...more });
/** The place in the lines at a time. */
const place = (time: string, id = 1) => `${Date.parse(at(time))}000000.${id}`;

const rowOf = (text: string) => {
  const found = rows().find((r) => r.lastElementChild!.textContent!.endsWith(text));
  if (!found) throw new Error(`no line ${text}`);
  return found;
};
const shown = () =>
  rows().map((r) => r.lastElementChild!.textContent!.replace(/^error/, ""));
const isMarked = (text: string) => {
  const found = rowOf(text);
  const label = within(found.lastElementChild as HTMLElement).queryByText("error");
  const bar = found.className.includes(BAR);
  expect(bar).toBe(label !== null);
  if (label) {
    expect(label.className).toContain("bg-destructive-subtle");
    expect(label.className).toContain("text-wrong");
    expect(label.className).toContain("select-none");
  }
  return bar;
};

/** Opens a container, and answers its first page. */
async function page(newestFirst: Line[], next: string | null = null, address = ERRORS) {
  open(address);
  await hub.containers(["vps-1", "shop-api"], ["vps-1", "redis"]);
  const request = await hub.lines(0, newestFirst, next);
  await pass(10);
  return request;
}
async function goLive() {
  fireEvent.click(screen.getByRole("switch"));
  const stream = await hub.stream();
  stream.ready();
  await vi.waitFor(() => expect(screen.getByRole("switch").textContent).toBe("Live"));
  return stream;
}
const params = (url: URL) => Object.fromEntries(url.searchParams);

describe.each([1440, 390])("error lines at %i px", (width) => {
  beforeEach(() => setWidth(width));

  test("are marked on stdout and on stderr, and nothing else is", async () => {
    await page(
      [
        line("No config file found, using defaults", { stream: "stderr" }),
        failed("broke on stderr", "13:00", { stream: "stderr" }),
        failed("broke on stdout"),
        line("all well"),
      ],
      null,
      SHOP,
    );
    expect(isMarked("broke on stdout")).toBe(true);
    expect(isMarked("broke on stderr")).toBe(true);
    expect(isMarked("all well")).toBe(false);
    expect(isMarked("No config file found, using defaults")).toBe(false);
  });

  test("are marked when they arrive live", async () => {
    await page([line("a")], null, SHOP);
    const stream = await goLive();
    stream.lines(
      "run.2",
      failed("live on stdout", "13:01"),
      failed("live on stderr", "13:01", { stream: "stderr" }),
      line("live and fine", { time: at("13:01"), stream: "stderr" }),
    );
    await drawn();
    expect(isMarked("live on stdout")).toBe(true);
    expect(isMarked("live on stderr")).toBe(true);
    expect(isMarked("live and fine")).toBe(false);
  });

  test("are marked in search results", async () => {
    open("/?search=broke");
    await hub.containers(["vps-1", "shop-api"]);
    await hub.lines(0, [failed("broke"), line("not broke")]);
    await screen.findByText("not broke");
    expect(isMarked("not broke")).toBe(false);
    expect(rows()[0]!.className).toContain(BAR);
  });

  test("keeps the text of one as text", async () => {
    await page([failed("<b>bold</b>"), failed("")]);
    expect(screen.getByText("<b>bold</b>", { exact: false })).toBeTruthy();
    expect(document.querySelector("tbody b")).toBeNull();
    expect(rows()[0]!.lastElementChild!.textContent).toBe("error");
  });
});

describe("“Only errors”", () => {
  test("asks for them with the chosen range, and puts it in the address", async () => {
    await page([line("all")], null, `${SHOP}&range=15m`);
    expect(theSwitch().checked).toBe(false);
    await toggle();
    const { url } = await hub.lines(1, [failed("boom")]);
    expect(url.searchParams.get("errors")).toBe("only");
    expect(url.searchParams.get("start")).toBe("2026-12-18T12:47:00.000Z");
    expect(location.search).toContain("range=15m&errors=only");
    await toggle();
    const all = await hub.lines(2, [line("all")]);
    expect(all.url.searchParams.has("errors")).toBe(false);
    expect(location.search).not.toContain("errors");
  });

  test("survives a reload", async () => {
    await page([failed("boom")]);
    cleanup();
    const before = hub.count("/api/containers");
    open(location.pathname + location.search);
    (await hub.request("/api/containers", before)).reply({
      body: { containers: [{ host: "vps-1", container: "shop-api" }] },
    });
    const { url } = await hub.lines(1, [failed("boom")]);
    expect(url.searchParams.get("errors")).toBe("only");
    expect(theSwitch().checked).toBe(true);
  });

  test("stays on over a change of range, another container and Back", async () => {
    await page([failed("boom")]);
    await radio("1 hour");
    let request = await hub.lines(1, [failed("boom")]);
    expect(params(request.url)).toMatchObject({ errors: "only" });
    expect(request.url.searchParams.has("start")).toBe(true);
    expect(location.search).toContain("range=1h&errors=only");

    fireEvent.click(screen.getByRole("link", { name: "redis" }));
    request = await hub.lines(2, [failed("redis boom")]);
    expect(params(request.url)).toMatchObject({ container: "redis", errors: "only" });
    expect(location.search).toContain("errors=only");
    expect(theSwitch().checked).toBe(true);

    history.back();
    request = await hub.lines(3, [failed("boom")]);
    expect(params(request.url)).toMatchObject({
      container: "shop-api",
      errors: "only",
    });
    expect(theSwitch().checked).toBe(true);
  });

  test("stays on in the fields of Custom", async () => {
    await page([failed("boom")]);
    await radio("Custom");
    await hub.lines(1, [failed("boom")]);
    const from = screen.getByLabelText<HTMLInputElement>("From");
    fireEvent.input(from, { target: { value: "2026-12-18T10:00" } });
    fireEvent.blur(from);
    const { url } = await hub.lines(2, [failed("boom")]);
    expect(params(url)).toMatchObject({
      errors: "only",
      start: "2026-12-18T04:30:00.000Z",
    });
  });

  test("is a row of its own on a phone, and stays on with its picker", async () => {
    setWidth(390);
    await page([line("all")], null, SHOP);
    const row = theSwitch().closest<HTMLElement>("[data-slot=checkbox]")!;
    expect(row.className).toContain("min-h-11");
    expect(row.closest("footer")).toBeTruthy();
    await toggle();
    await hub.lines(1, [failed("boom")]);
    fireEvent.change(screen.getByRole("combobox", { name: "Time range" }), {
      target: { value: "24h" },
    });
    const { url } = await hub.lines(2, [failed("boom")]);
    expect(params(url)).toMatchObject({ errors: "only" });
    expect(url.searchParams.has("start")).toBe(true);
  });

  test("around a line goes to the latest errors", async () => {
    const target = line("there");
    await page([], null, `${SHOP}&range=around&at=${target.cursor}`);
    await hub.lines(1, []);
    await toggle();
    const { url } = await hub.lines(2, [failed("boom")]);
    expect(params(url)).toMatchObject({ errors: "only", order: "newest" });
    expect(location.search).toBe("?host=vps-1&container=shop-api&errors=only");
  });

  test("stays on when “Go live” leaves a range that has an end", async () => {
    await page(
      [failed("old")],
      null,
      `${ERRORS}&range=custom&from=2026-12-17T01:00Z&to=2026-12-17T02:00Z`,
    );
    fireEvent.click(screen.getByRole("switch"));
    const { url } = await hub.lines(1, [failed("new")]);
    expect(params(url)).toMatchObject({ errors: "only" });
    expect(url.searchParams.has("end")).toBe(false);
    expect(location.search).toContain("errors=only");
  });

  test("says how many error lines there are", async () => {
    await page([failed("two"), failed("one")]);
    expect(screen.getByText("2 error lines, oldest first")).toBeTruthy();
    cleanup();
    open(ERRORS);
    await hub.lines(1, [failed("one")]);
    await screen.findByText("1 error line");
  });
});

describe.each([1440, 390])("the focus while following errors at %i px", (width) => {
  beforeEach(() => setWidth(width));

  const focused = () => document.activeElement;
  const list = () => screen.getByRole("region", { name: "Lines" });
  const olderButton = () =>
    screen.getByRole<HTMLButtonElement>("button", { name: /Load(ing)? older lines/ });
  /** Follows an empty view with more to read, and presses “Load older lines”. */
  async function pressed() {
    await page([], place("12:00"));
    const stream = await goLive();
    const button = olderButton();
    button.focus();
    fireEvent.click(button);
    await lineRequest({}, 1);
    return { stream, button };
  }

  test("goes from “Show all lines” to the list with the first error", async () => {
    await page([]);
    const stream = await goLive();
    const button = screen.getByRole("button", { name: "Show all lines" });
    button.focus();
    stream.lines("run.2", line("fine", { time: at("13:01") }));
    await drawn();
    expect(focused()).toBe(button);
    stream.lines("run.3", failed("boom", "13:01"));
    await drawn();
    expect(shown()).toEqual(["boom"]);
    expect(focused()).toBe(list());
  });

  test("goes from “Load older lines” to the list with the first error", async () => {
    await page([], place("12:00"));
    const stream = await goLive();
    olderButton().focus();
    stream.lines("run.2", failed("boom", "13:01"));
    await drawn();
    expect(focused()).toBe(list());
  });

  test("goes to the list also while older lines load", async () => {
    const { stream, button } = await pressed();
    expect(focused()).toBe(button);
    expect(button.getAttribute("aria-disabled")).toBe("true");
    expect(button.disabled).toBe(false);
    fireEvent.click(button);
    await pass(10);
    expect(lineRequests()).toHaveLength(2);
    stream.lines("run.2", failed("boom", "13:01"));
    await drawn();
    expect(focused()).toBe(list());
    await hub.lines(1, [failed("older", "11:00")]);
    await screen.findByText("older");
    expect(shown()).toEqual(["older", "boom"]);
    expect(focused()).toBe(list());
  });

  test("stays on the list's button while older lines load", async () => {
    await page([failed("boom")], place("12:00"));
    const button = olderButton();
    button.focus();
    fireEvent.click(button);
    await lineRequest({}, 1);
    expect(focused()).toBe(button);
    expect(button.getAttribute("aria-disabled")).toBe("true");
    expect(button.disabled).toBe(false);
    fireEvent.click(button);
    await pass(10);
    expect(lineRequests()).toHaveLength(2);
  });

  test.each([
    ["an empty page", { body: { lines: [], next: place("07:00"), position: "run.1" } }],
    ["a 500", { status: 500, body: { error: "internal error" } }],
  ])("stays on the button after %s", async (_, reply) => {
    const { button } = await pressed();
    (await lineRequest({}, 1)).reply(reply);
    await vi.waitFor(() => expect(button.hasAttribute("aria-disabled")).toBe(false));
    expect(button.disabled).toBe(false);
    expect(focused()).toBe(button);
    fireEvent.click(button);
    await lineRequest({}, 2);
  });

  test("goes to the list when a page brings lines", async () => {
    await pressed();
    await hub.lines(1, [failed("older", "11:00")]);
    await screen.findByText("older");
    expect(focused()).toBe(list());
  });

  test("goes to the switch when there is nothing more to read", async () => {
    await pressed();
    await hub.lines(1, []);
    await screen.findByRole("button", { name: "Show all lines" });
    expect(focused()).toBe(screen.getByRole("switch"));
  });
});

describe("pages of errors", () => {
  test("go on with the cursor, and say how far back the hub has read", async () => {
    await page([failed("newer")], place("08:32", 7));
    expect(screen.getByText("Read back to 14:02 on 18 December.")).toBeTruthy();
    fireEvent.click(older()!);
    const { url } = await hub.lines(1, [], place("07:00"));
    expect(params(url)).toMatchObject({ errors: "only", cursor: place("08:32", 7) });
    // A page can bring nothing, and only this says that it did something.
    await screen.findByText("Read back to 12:30 on 18 December.");
    fireEvent.click(older()!);
    await hub.lines(2, [failed("older", "06:00")]);
    await screen.findByText("older");
    expect(shown()).toEqual(["older", "newer"]);
    expect(older()).toBeNull();
    expect(screen.queryByText(/^Read back to/)).toBeNull();
  });

  test("have no note when all lines are shown", async () => {
    await page([line("a")], place("08:32"), SHOP);
    expect(older()).toBeTruthy();
    expect(screen.queryByText(/^Read back to/)).toBeNull();
  });

  test("that are empty with more to read don't say there are none", async () => {
    await page([], place("08:32"));
    const heading = () => screen.getByRole("heading", { level: 2 }).textContent;
    expect(heading()).toBe("No error lines yet, back to 14:02 on 18 December.");
    expect(screen.queryByText(/No error lines$|No lines/)).toBeNull();
    fireEvent.click(older()!);
    expect(screen.getByRole("button", { name: /Loading older lines/ })).toBeTruthy();
    (await hub.request("/api/lines", 1)).reply({
      status: 500,
      body: { error: "internal error" },
    });
    await screen.findByText("Older lines did not load. internal error");
    fireEvent.click(older()!);
    await hub.lines(2, [], place("07:00"));
    await vi.waitFor(() =>
      expect(heading()).toBe("No error lines yet, back to 12:30 on 18 December."),
    );
    fireEvent.click(older()!);
    const { url } = await hub.lines(3, [failed("found", "06:00")]);
    expect(params(url)).toMatchObject({ errors: "only", cursor: place("07:00") });
    await screen.findByText("found");
    expect(shown()).toEqual(["found"]);
  });

  test.each([
    ["", "No error lines", null],
    ["&range=1h", "No error lines in this range", "1h"],
  ])("that are empty at the end offer all lines: %j", async (range, title, kept) => {
    await page([], null, `${ERRORS}${range}`);
    expect(screen.getByRole("heading", { level: 2 }).textContent).toBe(title);
    expect(older()).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Show all lines" }));
    const { url } = await hub.lines(1, [line("all")]);
    expect(url.searchParams.has("errors")).toBe(false);
    expect(new URLSearchParams(location.search).get("range")).toBe(kept);
  });
});

describe("following with “Only errors” on", () => {
  test("shows error lines only, and counts only those while paused", async () => {
    await page([failed("a")]);
    const stream = await goLive();
    stream.lines("run.2", line("fine", { time: at("13:01") }), failed("b", "13:01"));
    await drawn();
    expect(shown()).toEqual(["a", "b"]);
    fireEvent.click(rowOf("a"));
    stream.lines("run.3", line("fine too", { time: at("13:02") }), failed("c", "13:02"));
    await drawn();
    expect(screen.getByRole("button", { name: "1 new line" })).toBeTruthy();
  });

  test("a late line older than what was read comes once, with its page", async () => {
    await page([failed("newest")], place("12:00"));
    const stream = await goLive();
    const late = failed("late", "11:00");
    stream.lines("run.2", late);
    await drawn();
    expect(shown()).toEqual(["newest"]);
    fireEvent.click(older()!);
    await hub.lines(1, [late, failed("oldest", "10:00")]);
    await screen.findByText("oldest");
    expect(shown()).toEqual(["oldest", "late", "newest"]);
  });

  test("a late line in what was read appears at once", async () => {
    await page([failed("newest")], place("12:00"));
    const stream = await goLive();
    stream.lines("run.2", failed("between", "12:30"));
    await drawn();
    expect(shown()).toEqual(["between", "newest"]);
  });

  test("compares places to the nanosecond, and then by their number", async () => {
    const ns = (n: number, id: number) => `${Date.parse(at("12:00"))}00000${n}.${id}`;
    const noon = (text: string, n: number, id: number) =>
      failed(text, "12:00", { cursor: ns(n, id) });
    await page([failed("newest")], ns(2, 5));
    const stream = await goLive();
    stream.lines(
      "run.2",
      noon("a nanosecond before", 1, 9),
      noon("a number before", 2, 4),
      noon("a number after", 2, 6),
      noon("a nanosecond after", 3, 1),
    );
    await drawn();
    expect(shown()).not.toContain("a nanosecond before");
    expect(shown()).not.toContain("a number before");
    expect(shown()).toContain("a number after");
    expect(shown()).toContain("a nanosecond after");
  });

  test("a line that comes while an older page is held back is not lost", async () => {
    await page([failed("newest")], place("12:00"));
    const stream = await goLive();
    fireEvent.click(older()!);
    await hub.request("/api/lines", 1);
    stream.lines("run.2", failed("meanwhile", "11:30"));
    await drawn();
    expect(shown()).toEqual(["newest"]);
    // The hub read the page before it stored that line, and the page reaches past it.
    await hub.lines(1, [], place("11:00"));
    await vi.waitFor(() => expect(shown()).toEqual(["meanwhile", "newest"]));
  });
});

describe("the search with “Only errors” on", () => {
  const field = () => screen.getByRole<HTMLInputElement>("searchbox");

  async function searched(address = "/?search=x&errors=only", lines = [failed("x1")]) {
    open(address);
    await hub.containers(["vps-1", "shop-api"]);
    const request = await hub.lines(0, lines);
    await pass(10);
    return request;
  }

  test("has it in the address and the request, also after Enter", async () => {
    await searched("/?search=x", [line("x1")]);
    await toggle();
    let request = await hub.lines(1, [failed("x2")]);
    expect(params(request.url)).toMatchObject({ text: "x", errors: "only" });
    expect(params(new URL(location.href))).toEqual({ search: "x", errors: "only" });
    fireEvent.submit(screen.getByRole("search"));
    request = await hub.lines(2, [failed("x3")]);
    expect(params(request.url)).toMatchObject({ text: "x", errors: "only" });
    expect(params(new URL(location.href))).toEqual({ search: "x", errors: "only" });
  });

  test("keeps it over Enter with a preset", async () => {
    await searched("/?search=x&range=1h&errors=only");
    fireEvent.submit(screen.getByRole("search"));
    const { url } = await hub.lines(1, [failed("x1")]);
    expect(params(url)).toMatchObject({ text: "x", errors: "only" });
    expect(url.searchParams.has("start")).toBe(true);
  });

  test("says that no error line has the text", async () => {
    await searched("/?search=x&errors=only", []);
    expect(screen.getByText("No error lines contain “x”.")).toBeTruthy();
    expect(field().value).toBe("x");
  });

  test("opens a result with all lines around it, and Back returns", async () => {
    const target = failed("x1");
    await searched("/?search=x&errors=only", [target]);
    fireEvent.click(rowOf("x1"));
    await waitFor(() =>
      expect(screen.getByRole("link", { name: "Show the lines around it" })).toBeTruthy(),
    );
    fireEvent.click(screen.getByRole("link", { name: "Show the lines around it" }));
    (await lineRequest({ order: "newest", limit: "250" })).reply({
      body: { lines: [target, line("before it")], next: null, position: "run.1" },
    });
    (await lineRequest({ order: "oldest" })).reply({
      body: { lines: [], next: null, position: "run.1" },
    });
    await screen.findByText("before it");
    expect(lineRequests({ errors: "only" })).toHaveLength(1);
    expect(location.search).not.toContain("errors");
    expect(theSwitch().checked).toBe(false);
    history.back();
    await vi.waitFor(() => expect(field()).toBeTruthy());
    expect(params(new URL(location.href))).toEqual({ search: "x", errors: "only" });
    expect(theSwitch().checked).toBe(true);
    expect(shown()).toEqual(["x1"]);
  });
});
