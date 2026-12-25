import { fireEvent, screen } from "@solidjs/testing-library";
import { beforeEach, describe, expect, test, vi } from "vite-plus/test";

import type { Line } from "./api";
import { addLines, KEEP } from "./live";
import {
  eventBytes,
  type FakeStream,
  hub,
  layOut,
  line,
  older,
  open,
  resized,
  row,
  setWidth,
  texts,
} from "./test-page";

// jsdom needs half a minute for 5,000 rows.
vi.mock(import("./live"), async (original) => ({
  ...(await original()),
  KEEP: 50 as never,
}));

const SHOP = "/?host=vps-1&container=shop-api";
const banner = () => document.querySelector("[data-slot=connection-banner]");
const theSwitch = () => screen.getByRole("switch");
const says = () => theSwitch().textContent;
const press = () => fireEvent.click(theSwitch());
const newLines = () =>
  screen.queryByRole("button", { name: /new lines?$|newest lines$/ });
const pass = (ms: number) => vi.advanceTimersByTimeAsync(ms);
const drawn = () => pass(200);
const list = () => screen.getByRole("region", { name: "Lines" });
const after = (n: number) => hub.streams[n]!.url.searchParams.get("after");

let hidden = false;
const setHidden = (to: boolean) => {
  hidden = to;
  document.dispatchEvent(new Event("visibilitychange"));
};

beforeEach(() => {
  hidden = false;
  vi.spyOn(document, "hidden", "get").mockImplementation(() => hidden);
  vi.useFakeTimers({
    now: Date.parse("2026-12-18T13:02:40.500Z"),
    toFake: ["Date", "setInterval", "clearInterval", "setTimeout", "clearTimeout"],
  });
});

/** Opens a container with lines `a` and `b`, up to position run.1. */
async function page(next: string | null = null, address = SHOP) {
  open(address);
  await hub.containers(["vps-1", "shop-api"], ["vps-1", "redis"]);
  const [a, b] = [line("a"), line("b")];
  await hub.lines(0, [b, a], next);
  await screen.findByText("b");
  return [a, b] as const;
}
/** The same, and follows. */
async function live(next: string | null = null) {
  await page(next);
  return follows();
}
/** Switches “Live” on, and lets the hub answer. */
async function follows() {
  press();
  const stream = await hub.stream();
  stream.ready();
  await vi.waitFor(() => expect(says()).toBe("Live"));
  return stream;
}
/** Gives each of the lines a height of 100, in a list of 150 that is at the bottom. */
function layout() {
  layOut(
    list(),
    () => 150,
    (r) => (r.hasAttribute("data-line") ? 100 : 0),
  );
  resized();
  fireEvent.scroll(list());
}
const scrollTo = (top: number) => {
  list().scrollTop = top;
  fireEvent.scroll(list());
};

describe("the switch", () => {
  test("is off at first, and opens no stream", async () => {
    await page();
    expect(says()).toBe("Go live");
    expect(theSwitch().getAttribute("aria-checked")).toBe("false");
    expect(hub.streams).toHaveLength(0);
  });

  test("says “Live” only once the hub has answered", async () => {
    await page();
    press();
    const stream = await hub.stream();
    expect(stream.url.pathname).toBe("/api/live");
    expect(Object.fromEntries(stream.url.searchParams)).toEqual({
      host: "vps-1",
      container: "shop-api",
      after: "run.1",
    });
    expect(says()).toBe("Go live");
    await pass(600);
    expect(says()).toBe("Reconnecting");
    stream.ready();
    await vi.waitFor(() => expect(says()).toBe("Live"));
    expect(theSwitch().getAttribute("aria-checked")).toBe("true");
    expect(screen.getByText("Following. New lines appear at the bottom.")).toBeTruthy();
  });

  test("off closes the stream, and on again goes on from there", async () => {
    const stream = await live();
    stream.lines("run.2", line("c"));
    await drawn();
    press();
    expect(stream.closed).toBe(true);
    expect(says()).toBe("Go live");
    press();
    await hub.stream(1);
    expect(after(1)).toBe("run.2");
  });

  test("stays on when another container is chosen, with one stream", async () => {
    const stream = await live();
    fireEvent.click(screen.getByRole("link", { name: "redis" }));
    expect(stream.closed).toBe(true);
    await hub.lines(1, [line("from redis")], null, "run.7");
    const second = await hub.stream(1);
    expect(second.url.searchParams.get("container")).toBe("redis");
    expect(after(1)).toBe("run.7");
    expect(hub.streams).toHaveLength(2);
  });

  test("a range with an end moves to Latest, and choosing one switches it off", async () => {
    await page(null, `${SHOP}&range=custom&from=2026-12-17T01:00Z&to=2026-12-17T02:00Z`);
    press();
    expect(location.search).not.toContain("range");
    const { url } = await hub.lines(1, [line("newest")], null, "run.9");
    expect(url.searchParams.has("end")).toBe(false);
    await screen.findByText("newest");
    const stream = hub.streams.at(-1)!;
    expect(stream.url.searchParams.get("after")).toBe("run.9");
    stream.ready();
    await vi.waitFor(() => expect(says()).toBe("Live"));
    expect(hub.streams.filter((s) => !s.closed)).toHaveLength(1);
    fireEvent.click(screen.getByRole("radio", { name: "Custom" }));
    await vi.waitFor(() => expect(stream.closed).toBe(true));
    expect(theSwitch().getAttribute("aria-checked")).toBe("false");
  });

  test("is beside the range on a phone", async () => {
    setWidth(390);
    await page();
    const picker = screen.getByRole("combobox", { name: "Time range" });
    expect(picker.parentElement!.contains(theSwitch())).toBe(true);
  });

  test("leaves no stream behind when the page goes", async () => {
    const stream = await live();
    const { cleanup } = await import("@solidjs/testing-library");
    cleanup();
    expect(stream.closed).toBe(true);
    await pass(60_000);
    expect(hub.streams).toHaveLength(1);
  });
});

describe("time limits", () => {
  test("comments before “ready” do not keep a stream open", async () => {
    await page();
    press();
    const stream = await hub.stream();
    const comment = new TextEncoder().encode(":\n\n");
    const comments = async (seconds: number) => {
      for (let i = 0; i < seconds; i++) {
        await pass(1000);
        stream.send(comment);
      }
    };
    await comments(14);
    expect(stream.closed).toBe(false);
    await comments(2);
    expect(stream.closed).toBe(true);
    expect(banner()!.textContent).toContain("Can't reach the hub");
    await pass(2000);
    const second = await hub.stream(1);
    second.ready();
    await vi.waitFor(() => expect(says()).toBe("Live"));
  });

  test("a late “ready” starts the 40 seconds afresh", async () => {
    await page();
    press();
    const stream = await hub.stream();
    await pass(14_000);
    stream.ready();
    await vi.waitFor(() => expect(says()).toBe("Live"));
    await pass(39_000);
    expect(stream.closed).toBe(false);
    await pass(2000);
    expect(stream.closed).toBe(true);
  });

  test("a stream that beats stays open for longer than 5 minutes", async () => {
    const stream = await live();
    for (let i = 0; i < 24; i++) {
      await pass(15_000);
      stream.say("beat", { position: "run.1" });
    }
    await drawn();
    expect(stream.closed).toBe(false);
    expect(hub.streams).toHaveLength(1);
    expect(says()).toBe("Live");
  });
});

describe("new lines", () => {
  test("show at the bottom, once each, and as text", async () => {
    const stream = await live();
    const c = line("<b>c</b>");
    stream.lines("run.2", c);
    stream.lines("run.3", c, line("d"));
    await drawn();
    expect(texts()).toEqual(["a", "b", "<b>c</b>", "d"]);
    expect(document.querySelector("tbody b")).toBeNull();
  });

  test("a late one goes to its place by time", async () => {
    await page();
    press();
    const stream = await hub.stream();
    stream.ready();
    stream.lines("run.2", line("late", { time: "2026-12-18T13:02:12.500000000Z" }));
    stream.lines("run.3", line("later", { time: "2026-12-18T13:02:13.000000000Z" }));
    stream.lines("run.4", line("latest", { time: "2026-12-18T13:02:12.000000000Z" }));
    await drawn();
    expect(texts()).toEqual(["a", "b", "latest", "late", "later"]);
  });

  test("older than the list wait for “Load older lines”", async () => {
    const stream = await live("1.1");
    const old = line("old", { time: "2026-12-18T13:00:00.000000000Z" });
    stream.lines("run.2", old);
    await drawn();
    expect(texts()).toEqual(["a", "b"]);
    fireEvent.click(older()!);
    await hub.lines(1, [old]);
    await screen.findByText("old");
    expect(texts()).toEqual(["old", "a", "b"]);
  });

  test("that the page of older lines just missed still show, and only once", async () => {
    const stream = await live("1.1");
    fireEvent.click(older()!);
    const at = (second: number) => ({ time: `2026-12-18T13:00:0${second}.000000000Z` });
    const [one, two, three] = [line("1", at(1)), line("2", at(2)), line("3", at(3))];
    // The hub read its page before `two` was stored, and after `three`.
    stream.lines("run.2", two, three);
    await drawn();
    expect(texts()).toEqual(["a", "b"]);
    await hub.lines(1, [three, one]);
    await screen.findByText("1");
    expect(texts()).toEqual(["1", "2", "3", "a", "b"]);
  });

  test("before the range do not show", async () => {
    await page(null, `${SHOP}&range=15m`);
    press();
    const stream = await hub.stream();
    stream.ready();
    stream.lines(
      "run.2",
      line("too old", { time: "2026-12-18T12:00:00.000000000Z" }),
      line("c"),
    );
    await drawn();
    expect(texts()).toEqual(["a", "b", "c"]);
  });

  test("fill a list that had none", async () => {
    open(SHOP);
    await hub.lines(0, []);
    await screen.findByText(/has no lines from this container/);
    press();
    const stream = await hub.stream();
    stream.ready();
    stream.lines("run.2", line("first"));
    await drawn();
    expect(texts()).toEqual(["first"]);
  });

  test("keep only the newest, and the rest can be loaded", async () => {
    const stream = await live();
    const many = Array.from({ length: KEEP }, (_, i) => line(`n${i}`));
    stream.lines("run.2", ...many);
    await drawn();
    expect(texts()).toHaveLength(KEEP);
    expect(texts()[0]).toBe("n0");
    fireEvent.click(older()!);
    const { url } = await hub.lines(1, [line("b"), line("a")]);
    expect(url.searchParams.get("cursor")).toBe(many[0]!.cursor);
  });
});

describe("pausing", () => {
  test("by scrolling up counts the lines, and the button goes to them", async () => {
    const stream = await live();
    layout();
    scrollTo(0);
    expect(says()).toBe("Paused");
    expect(newLines()).toBeNull();
    expect(
      screen.getByText("Paused while you read. The hub is still storing new lines."),
    ).toBeTruthy();
    stream.lines("run.2", line("c"));
    await drawn();
    expect(newLines()!.textContent).toBe("1 new line");
    stream.lines("run.3", line("d"));
    await drawn();
    expect(newLines()!.textContent).toBe("2 new lines");
    expect(texts()).toEqual(["a", "b"]);
    expect(list().scrollTop).toBe(0);
    fireEvent.click(newLines()!);
    expect(texts()).toEqual(["a", "b", "c", "d"]);
    expect(says()).toBe("Live");
    expect(newLines()).toBeNull();
    expect(list().scrollTop).toBe(400 - 150);
    expect(document.activeElement).toBe(theSwitch());
    stream.lines("run.4", line("e"));
    await drawn();
    expect(texts()).toHaveLength(5);
  });

  test("holds even when the browser has not yet reported the scroll", async () => {
    const stream = await live();
    layout();
    stream.lines("run.2", line("c"));
    list().scrollTop = 0;
    await drawn();
    expect(says()).toBe("Paused");
    expect(list().scrollTop).toBe(0);
    expect(texts()).toEqual(["a", "b"]);
    expect(newLines()!.textContent).toBe("1 new line");
  });

  test("by opening a line, and the switch goes on", async () => {
    const stream = await live();
    fireEvent.click(row("a"));
    expect(says()).toBe("Paused");
    stream.lines("run.2", line("c"));
    await drawn();
    expect(texts()).toEqual(["a", "b"]);
    press();
    expect(texts()).toEqual(["a", "b", "c"]);
    expect(says()).toBe("Live");
    expect(screen.queryByRole("region", { name: "Line details" })).toBeNull();
  });

  test("drops nothing that the reader is looking at, however much arrives", async () => {
    const stream = await live();
    fireEvent.click(row("a"));
    for (let i = 0; i < 3; i++) {
      const many = Array.from({ length: KEEP }, (_, n) => line(`${i}-${n}`));
      stream.lines(`run.${i + 2}`, ...many);
      await drawn();
    }
    expect(texts()).toEqual(["a", "b"]);
    expect(newLines()!.textContent).toBe("150 new lines");
    fireEvent.click(newLines()!);
    expect(texts()).toHaveLength(KEEP);
    expect([texts()[0], texts().at(-1)]).toEqual(["2-0", `2-${KEEP - 1}`]);
    expect(older()).toBeTruthy();
  });

  test("and switching off and on again loses no line", async () => {
    const stream = await live();
    fireEvent.click(row("a"));
    stream.lines("run.2", line("c"));
    await drawn();
    // Lost while paused, so that the switch turns it off.
    hub.up = false;
    stream.fail();
    await vi.waitFor(() => expect(says()).toBe("Reconnecting"));
    press();
    hub.up = true;
    press();
    await vi.waitFor(() => expect(hub.streams.at(-1)!.closed).toBe(false));
    expect(hub.streams.at(-1)!.url.searchParams.get("after")).toBe("run.1");
  });
});

describe("a lost connection", () => {
  test("says so, tries again, and goes on after the last line heard", async () => {
    const stream = await live();
    stream.lines("run.5", line("c"));
    await pass(10_000);
    hub.up = false;
    stream.fail();
    await vi.waitFor(() => expect(banner()).toBeTruthy());
    expect(says()).toBe("Reconnecting");
    expect(banner()!.textContent).toContain(
      "Lines stored in the meantime will load when it's back.",
    );
    expect(document.querySelectorAll("[data-slot=connection-banner]")).toHaveLength(1);
    expect(texts()).toEqual(["a", "b", "c"]);
    hub.up = true;
    await pass(2000);
    const second = hub.streams.at(-1)!;
    expect(second.url.searchParams.get("after")).toBe("run.5");
    second.ready();
    second.lines("run.6", line("d"));
    await drawn();
    expect(says()).toBe("Live");
    expect(banner()).toBeNull();
    expect(texts()).toEqual(["a", "b", "c", "d"]);
  });

  test("shares the wait with the other requests", async () => {
    const stream = await live("1.1");
    await pass(10_000);
    hub.up = false;
    stream.fail();
    await vi.waitFor(() => expect(banner()).toBeTruthy());
    fireEvent.click(older()!);
    await pass(0);
    expect(document.querySelectorAll("[data-slot=connection-banner]")).toHaveLength(1);
    const before = [
      hub.streams.length,
      hub.refused.filter((u) => u.pathname === "/api/lines").length,
    ];
    await pass(2000);
    expect([
      hub.streams.length,
      hub.refused.filter((u) => u.pathname === "/api/lines").length,
    ]).toEqual([before[0]! + 1, before[1]! + 1]);
  });

  test("a proxy that says the hub is down is one too", async () => {
    const stream = await live();
    await pass(10_000);
    hub.up = false;
    hub.proxy = 502;
    stream.fail();
    await vi.waitFor(() => expect(banner()).toBeTruthy());
    expect(says()).toBe("Reconnecting");
  });

  test("is noticed when the hub says nothing for too long", async () => {
    const stream = await live();
    for (let i = 0; i < 4; i++) {
      await pass(15_000);
      stream.say("beat", { position: "run.1" });
    }
    expect(stream.closed).toBe(false);
    await pass(39_000);
    expect(stream.closed).toBe(false);
    await pass(2000);
    expect(stream.closed).toBe(true);
    await vi.waitFor(() => expect(hub.streams).toHaveLength(2));
  });

  test("is not seen in a long line that takes its time", async () => {
    const stream = await live();
    // 4 MB at 50 kB/s. The letters of two bytes are cut in the middle, too.
    const text = `${"é".repeat(1_999_999)}!!!`;
    const bytes = eventBytes("lines", { position: "run.2", lines: [line(text)] });
    for (let at = 0; at < bytes.length; at += 50_001) {
      expect(texts()).toHaveLength(2);
      stream.send(bytes.subarray(at, at + 50_001));
      await pass(1000);
    }
    await drawn();
    expect(texts().at(-1) === text).toBe(true);
    expect(hub.streams).toHaveLength(1);
    // The next event is whole again.
    stream.lines("run.3", line("c"));
    await drawn();
    expect(texts().at(-1)).toBe("c");
  });

  test("is noticed when a long line stops halfway, and the line comes again", async () => {
    const stream = await live();
    const long = line("x".repeat(1000));
    const bytes = eventBytes("lines", { position: "run.2", lines: [long] });
    stream.send(bytes.subarray(0, 500));
    await pass(39_000);
    expect(stream.closed).toBe(false);
    await pass(2000);
    expect(stream.closed).toBe(true);
    const second = await hub.stream(1);
    expect(after(1)).toBe("run.1");
    second.ready();
    second.lines("run.2", long);
    await drawn();
    expect(texts()).toEqual(["a", "b", long.text]);
  });

  test("a stream that is cut at once again and again is not asked for without a pause", async () => {
    const stream = await live();
    stream.fail();
    await vi.waitFor(() => expect(banner()).toBeTruthy());
    expect(hub.streams).toHaveLength(1);
    await pass(2000);
    expect(hub.streams).toHaveLength(2);
  });

  test("with a hub that wants a login shows the login, and goes on after it", async () => {
    hub.password = true;
    const stream = await live();
    stream.lines("run.5", line("c"));
    await pass(10_000);
    hub.loggedIn = false;
    hub.expired = true;
    stream.fail();
    // The browser hides the 401 from the page.
    const refused = await hub.stream(1);
    refused.fail();
    const field = await screen.findByLabelText("Password");
    expect(banner()).toBeNull();
    fireEvent.input(field, { target: { value: "made-up" } });
    fireEvent.submit((field as HTMLInputElement).form!);
    hub.loggedIn = true;
    (await hub.request("/api/login")).reply({ body: { logged_in: true } });
    await hub.stream(2);
    expect(after(2)).toBe("run.5");
    expect(texts()).toEqual(["a", "b", "c"]);
  });
});

describe("when the hub can't say what was missed", () => {
  test.each([
    ["restart", "The hub was restarted. These are its newest lines."],
    ["missed", "Too many lines arrived meanwhile to add them all. These are the newest."],
  ])("after a %s the newest lines load again, and it says so", async (reason, text) => {
    const stream = await live();
    stream.say("reset", { position: "new.3", reason });
    expect(texts()).toEqual(["a", "b"]);
    const [y, z] = [line("y"), line("z")];
    await hub.lines(1, [z, y], null, "new.4");
    await screen.findByText("z");
    expect(texts()).toEqual(["y", "z"]);
    expect(screen.getByText(text)).toBeTruthy();
    const second = await hub.stream(1);
    expect(after(1)).toBe("new.4");
    second.ready();
    await vi.waitFor(() => expect(says()).toBe("Live"));
    fireEvent.click(screen.getByRole("button", { name: "Close this message" }));
    expect(screen.queryByText(text)).toBeNull();
  });

  test("a paused reader keeps their lines until they ask", async () => {
    const stream = await live();
    fireEvent.click(row("a"));
    stream.say("reset", { position: "new.3", reason: "restart" });
    stream.lines("new.4", line("z"));
    await drawn();
    expect(texts()).toEqual(["a", "b"]);
    expect(hub.count("/api/lines")).toBe(1);
    expect(newLines()!.textContent).toBe("Show the newest lines");
    fireEvent.click(newLines()!);
    await hub.lines(1, [line("z")], null, "new.5");
    await screen.findByText("z");
    expect(texts()).toEqual(["z"]);
    await hub.stream(1);
    expect(after(1)).toBe("new.5");
  });

  test("a reader who pauses while they load keeps their lines too", async () => {
    const stream = await live();
    stream.say("reset", { position: "new.3", reason: "restart" });
    await hub.request("/api/lines", 1);
    fireEvent.click(row("a"));
    await hub.lines(1, [line("z")], null, "new.4");
    await vi.waitFor(() => expect(newLines()).toBeTruthy());
    expect(texts()).toEqual(["a", "b"]);
    await hub.stream(1);
    expect(after(1)).toBe("new.4");
  });
});

describe("a tab out of sight", () => {
  test("lets go after a minute, and catches up when it is back", async () => {
    const stream = await live();
    stream.lines("run.5", line("c"));
    setHidden(true);
    await pass(59_000 - 20_000);
    stream.say("beat", { position: "run.6" });
    await pass(20_000);
    expect(stream.closed).toBe(false);
    await pass(2000);
    expect(stream.closed).toBe(true);
    await pass(60_000);
    expect(hub.streams).toHaveLength(1);
    expect(banner()).toBeNull();
    setHidden(false);
    const second = await hub.stream(1);
    expect(after(1)).toBe("run.6");
    second.ready();
    second.lines("run.7", line("d"));
    await drawn();
    expect(texts()).toEqual(["a", "b", "c", "d"]);
  });

  test("stays connected when it is back sooner", async () => {
    const stream = await live();
    setHidden(true);
    await pass(30_000);
    stream.say("beat", { position: "run.1" });
    setHidden(false);
    await pass(35_000);
    expect(stream.closed).toBe(false);
  });
});

const focused = () => document.activeElement;
const timeOf = (text: string) => row(text).querySelector("button")!;
const many = () => Array.from({ length: KEEP }, (_, i) => line(`n${i}`));
const earlier = { time: "2026-12-18T13:00:00.000000000Z" };

describe("the focus after a reload", () => {
  /** Says that the lines can't be added to, and answers the load that follows. */
  async function reload(stream: FakeStream, reason: string, ...newestFirst: Line[]) {
    const n = hub.count("/api/lines");
    stream.say("reset", { position: "new.3", reason });
    await hub.lines(n, newestFirst, null, "new.4");
  }

  describe.each(["restart", "missed"])("for “%s”", (reason) => {
    describe.each([1440, 390])("at %i px", (width) => {
      beforeEach(() => setWidth(width));

      test("stays on its line when that comes again", async () => {
        const [a] = await page();
        const stream = await follows();
        const before = timeOf("a");
        before.focus();
        await reload(stream, reason, line("z"), a);
        await screen.findByText("z");
        expect(focused()).not.toBe(before);
        expect(focused()).toBe(timeOf("a"));
      });

      test("goes to the list when its line is gone", async () => {
        const stream = await live();
        timeOf("a").focus();
        await reload(stream, reason, line("z"), line("y"));
        await screen.findByText("z");
        expect(focused()).toBe(list());
      });

      test("goes to the list from “Load older lines” while that loads", async () => {
        const stream = await live("1.1");
        const button = older()!;
        button.focus();
        fireEvent.click(button);
        await hub.request("/api/lines", 1);
        stream.say("reset", { position: "new.3", reason });
        await hub.request("/api/lines", 2);
        expect(focused()).toBe(button);
        await hub.lines(2, [line("z")], "1.1", "new.4");
        await screen.findByText("z");
        expect(focused()).toBe(list());
      });

      test("stays where it is outside the lines", async () => {
        const stream = await live();
        theSwitch().focus();
        const before = focused();
        await reload(stream, reason, line("z"));
        await screen.findByText("z");
        expect(focused()).toBe(before);
      });
    });
  });

  /**
   * Heights for every list, also one not made yet: `layOut` takes a single element.
   * Each line is 100 high, in a view of 150.
   */
  function layOutEveryList() {
    const tops = new WeakMap<Element, number>();
    const linesIn = (list: Element) => [...list.querySelectorAll("tr[data-line]")];
    const total = (list: Element) => linesIn(list).length * 100;
    const proto = Element.prototype;
    vi.spyOn(proto, "clientHeight", "get").mockReturnValue(150);
    vi.spyOn(proto, "scrollHeight", "get").mockImplementation(function (this: Element) {
      return total(this);
    });
    vi.spyOn(proto, "scrollTop", "get").mockImplementation(function (this: Element) {
      return tops.get(this) ?? 0;
    });
    vi.spyOn(proto, "scrollTop", "set").mockImplementation(function (
      this: Element,
      to: number,
    ) {
      tops.set(this, Math.max(0, Math.min(to, total(this) - 150)));
    });
    vi.spyOn(proto, "getBoundingClientRect").mockImplementation(function (this: Element) {
      const row = this.closest("tr[data-line]");
      if (!row) return new DOMRect();
      const list = row.closest("section")!;
      const y = linesIn(list).indexOf(row) * 100 - list.scrollTop;
      // A line's time is 20 high, at the top of its row.
      return new DOMRect(0, y, 0, this === row ? 100 : 20);
    });
  }

  test("stays on its line when that is in view only at the bottom", async () => {
    const [a] = await page();
    const stream = await follows();
    timeOf("a").focus();
    layOutEveryList();
    // `a` is the newest of four: below the view until the new list is at its bottom.
    await reload(stream, "restart", a, line("z"), line("y"), line("x"));
    await screen.findByText("z");
    expect(focused()).toBe(timeOf("a"));
  });

  test("is on the switch when no lines come", async () => {
    const stream = await live();
    timeOf("a").focus();
    await reload(stream, "restart");
    await screen.findByText(/has no lines from this container/);
    expect(focused()).toBe(theSwitch());
  });

  test("is on the switch when an error comes", async () => {
    const stream = await live();
    timeOf("a").focus();
    stream.say("reset", { position: "new.3", reason: "restart" });
    (await hub.request("/api/lines", 1)).reply({
      status: 500,
      body: { error: "internal error" },
    });
    await screen.findByText("internal error");
    expect(focused()).toBe(theSwitch());
  });
});

test("the first live line takes the focus from “Show the latest lines”", async () => {
  open(`${SHOP}&range=15m`);
  await hub.lines(0, []);
  const button = await screen.findByRole("button", { name: "Show the latest lines" });
  const stream = await follows();
  button.focus();
  stream.lines("run.2", line("first"));
  await drawn();
  expect(texts()).toEqual(["first"]);
  expect(focused()).toBe(list());
});

test("a late scroll of the old list is ignored", async () => {
  const stream = await live();
  const old = list();
  stream.say("reset", { position: "new.3", reason: "restart" });
  await hub.lines(1, [line("z"), line("y")], null, "new.4");
  await screen.findByText("z");
  expect(old.isConnected).toBe(false);
  const heard = vi.fn((event: Event) => event.preventDefault());
  window.addEventListener("error", heard);
  fireEvent.scroll(old);
  window.removeEventListener("error", heard);
  expect(heard).not.toHaveBeenCalled();
});

describe("no free connection", () => {
  /** Lets this many seconds pass with a stream that beats, and no banner. */
  async function waits(stream: FakeStream, seconds: number) {
    for (let i = 1; i <= seconds; i++) {
      await pass(1000);
      if (i % 15 === 0) stream.say("beat", { position: "run.1" });
      expect(banner()).toBeNull();
    }
  }

  test("shows no banner while the stream is connected", async () => {
    const stream = await live("1.1");
    hub.silent = true;
    fireEvent.click(older()!);
    await waits(stream, 60);
    expect(says()).toBe("Live");
    hub.silent = false;
    expect(hub.count("/api/lines")).toBe(1);
    await pass(17_000);
    expect(hub.count("/api/lines")).toBe(2);
    await hub.lines(1, [line("old", earlier)]);
    await screen.findByText("old");
    expect(texts()).toEqual(["old", "a", "b"]);
    expect(banner()).toBeNull();
  });

  test("shows the banner once the stream is cut", async () => {
    const stream = await live("1.1");
    hub.silent = true;
    fireEvent.click(older()!);
    await waits(stream, 20);
    stream.fail();
    await vi.waitFor(() => expect(banner()).toBeTruthy());
  });

  test("shows the banner for silence after the stream was closed", async () => {
    const stream = await live("1.1");
    press();
    expect(stream.closed).toBe(true);
    await pass(100);
    hub.silent = true;
    fireEvent.click(older()!);
    await pass(15_000);
    expect(banner()).toBeTruthy();
  });

  test("shows the banner at once when a request is refused", async () => {
    await live("1.1");
    hub.up = false;
    fireEvent.click(older()!);
    await pass(0);
    expect(banner()).toBeTruthy();
  });
});

test("going on cancels the older lines on their way", async () => {
  const stream = await live("1.1");
  fireEvent.click(older()!);
  await hub.request("/api/lines", 1);
  fireEvent.click(row("a"));
  stream.lines("run.2", ...many());
  await drawn();
  fireEvent.click(newLines()!);
  expect(texts()).toHaveLength(KEEP);
  await hub.lines(1, [line("x", earlier)]);
  await pass(10);
  expect(texts()).toHaveLength(KEEP);
  expect(texts()).not.toContain("x");
});

test("nothing is dropped while older lines load", async () => {
  const stream = await live("1.1");
  fireEvent.click(older()!);
  await hub.request("/api/lines", 1);
  stream.lines("run.2", ...many());
  await drawn();
  expect(texts()).toHaveLength(KEEP + 2);
  expect(texts().slice(0, 2)).toEqual(["a", "b"]);
  await hub.lines(1, [line("x", earlier)]);
  await screen.findByText("x");
  expect(texts().slice(0, 4)).toEqual(["x", "a", "b", "n0"]);
  stream.lines("run.3", line("last"));
  await drawn();
  expect(texts()).toHaveLength(KEEP);
  expect(texts().at(-1)).toBe("last");
});

test("the focus goes to the list when its line is dropped", async () => {
  const stream = await live();
  timeOf("a").focus();
  stream.lines("run.2", ...many());
  await drawn();
  expect(texts()).not.toContain("a");
  expect(focused()).toBe(list());
});

test("lines with the same time are in the order they were stored", () => {
  const cursor = (id: number): Partial<Line> => ({ cursor: `1.${id}` });
  const [nine, ten, hundred] = [9, 10, 100].map((id) => line(`${id}`, cursor(id)));
  const all = addLines([ten!], [hundred!, nine!, ten!]);
  expect(all.map((l) => l.text)).toEqual(["9", "10", "100"]);
});
