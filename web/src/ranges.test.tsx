import { fireEvent, screen } from "@solidjs/testing-library";
import { describe, expect, test, vi } from "vite-plus/test";

import { hub, line, older, open, texts } from "./test-page";

const SHOP = "/?host=vps-1&container=shop-api";
/** Ark UI applies a click a moment later, so this waits for it. */
const choose = async (name: string) => {
  const radio = screen.getByRole<HTMLInputElement>("radio", { name });
  fireEvent.click(radio);
  await vi.waitFor(() => expect(radio.closest("label")!.dataset.state).toBe("checked"));
};
const chosen = () =>
  (screen.getAllByRole("radio") as HTMLInputElement[]).find((r) => r.checked)!.value;
const bounds = (url: URL) => [url.searchParams.get("start"), url.searchParams.get("end")];
const field = (name: string) => screen.getByLabelText<HTMLInputElement>(name);
/** The tests run in Asia/Kolkata, where this is 18:32 on Friday. */
const stopClock = (now = "2026-12-18T13:02:40.500Z") =>
  vi.useFakeTimers({
    now: Date.parse(now),
    toFake: ["Date", "setInterval", "clearInterval"],
  });

describe("ranges", () => {
  test("start at Latest, which has no bounds", async () => {
    open(SHOP);
    expect(bounds((await hub.lines(0, [line("a")])).url)).toEqual([null, null]);
    expect(chosen()).toBe("latest");
    expect(screen.queryByText(/^Since/)).toBeNull();
  });

  test.each([
    ["15 min", "2026-12-18T12:47:00.000Z", "Since 18:17"],
    ["1 hour", "2026-12-18T12:02:00.000Z", "Since 17:32"],
    ["24 hours", "2026-12-17T13:02:00.000Z", "Since 17 Dec, 18:32"],
  ])("%s asks from its start, and says since when", async (name, start, text) => {
    stopClock();
    open(SHOP);
    await hub.lines(0, [line("old")]);
    await choose(name);
    expect(bounds((await hub.lines(1, [line("new")])).url)).toEqual([start, null]);
    await screen.findByText("new");
    expect(texts()).toEqual(["new"]);
    expect(screen.getByText(text)).toBeTruthy();
  });

  test("older pages keep the start, however much later they are asked for", async () => {
    stopClock();
    open(SHOP);
    await choose("15 min");
    await hub.lines(1, [line("b")], "1.1");
    await screen.findByText("b");
    vi.setSystemTime(Date.parse("2026-12-18T14:30:00Z"));
    fireEvent.click(older()!);
    const { url } = await hub.lines(2, [line("a")]);
    expect(bounds(url)).toEqual(["2026-12-18T12:47:00.000Z", null]);
    expect(url.searchParams.get("cursor")).toBe("1.1");
  });

  test("a late answer for the previous range is ignored", async () => {
    open(SHOP);
    await hub.request("/api/lines", 0);
    await choose("1 hour");
    await hub.lines(1, [line("from the hour")]);
    await screen.findByText("from the hour");
    const late = await hub.lines(0, [line("from latest")], "1.1");
    expect(late.signal.aborted).toBe(true);
    await new Promise((done) => setTimeout(done, 20));
    expect(texts()).toEqual(["from the hour"]);
    expect(older()).toBeNull();
  });

  test("the title and the controls stay while loading, empty, and after a failure", async () => {
    open(SHOP);
    await hub.lines(0, [line("a")]);
    await screen.findByText("a");
    const there = () => {
      expect(screen.getByRole("heading", { name: "shop-api" })).toBeTruthy();
      expect(screen.getByText("ghcr.io/example/shop-api:1.8.2")).toBeTruthy();
      expect(screen.getAllByRole("radio")).toHaveLength(5);
    };
    await choose("15 min");
    expect(screen.getByText("Loading lines…")).toBeTruthy();
    there();
    await hub.lines(1, []);
    expect(await screen.findByText("No lines in this range")).toBeTruthy();
    there();
    await choose("1 hour");
    (await hub.request("/api/lines", 2)).reply({ status: 500, body: { error: "oh no" } });
    expect((await screen.findByRole("alert")).textContent).toContain("oh no");
    there();
  });

  test("changing the range closes the details", async () => {
    open(SHOP);
    await hub.lines(0, [line("a")]);
    fireEvent.click(await screen.findByText("a"));
    expect(screen.getByRole("region", { name: "Line details" })).toBeTruthy();
    await choose("1 hour");
    expect(screen.queryByRole("region", { name: "Line details" })).toBeNull();
  });
});

describe("custom", () => {
  async function openCustom() {
    stopClock();
    open(SHOP);
    await choose("Custom");
    return hub.lines(1, [line("a")]);
  }

  test("opens with the last hour and includes the minute of “to”", async () => {
    const { url } = await openCustom();
    expect([field("From").value, field("to").value]).toEqual([
      "2026-12-18T17:32",
      "2026-12-18T18:32",
    ]);
    expect(bounds(url)).toEqual(["2026-12-18T12:02:00.000Z", "2026-12-18T13:03:00.000Z"]);
  });

  test("applies on leaving a field and on Enter, not while typing", async () => {
    await openCustom();
    fireEvent.input(field("From"), { target: { value: "2026-12-17T00:00" } });
    fireEvent.change(field("From"));
    expect(hub.count("/api/lines")).toBe(2);
    fireEvent.blur(field("From"));
    expect(bounds((await hub.request("/api/lines", 2)).url)[0]).toBe(
      "2026-12-16T18:30:00.000Z",
    );
    fireEvent.input(field("to"), { target: { value: "2026-12-17T12:00" } });
    fireEvent.keyDown(field("to"), { key: "Enter" });
    expect(bounds((await hub.request("/api/lines", 3)).url)).toEqual([
      "2026-12-16T18:30:00.000Z",
      "2026-12-17T06:31:00.000Z",
    ]);
    // Leaving it after that changes nothing, so it asks nothing.
    fireEvent.blur(field("to"));
    expect(hub.count("/api/lines")).toBe(4);
  });

  test.each([
    ["2026-12-18T18:33", "“From” is after “to”."],
    ["", "Fill in both dates and times."],
  ])("with From at “%s” says so and asks nothing", async (value, message) => {
    await openCustom();
    await screen.findByText("a");
    const before = location.search;
    fireEvent.input(field("From"), { target: { value } });
    fireEvent.blur(field("From"));
    expect(screen.getByRole("alert").textContent).toBe(message);
    expect(hub.count("/api/lines")).toBe(2);
    expect(location.search).toBe(before);
    expect(texts()).toEqual(["a"]);
  });
});

describe("custom, at the edges", () => {
  const set = (name: string, value: string) => {
    fireEvent.input(field(name), { target: { value } });
    fireEvent.blur(field(name));
  };

  test("a field left alone keeps its time in the hour that comes twice", async () => {
    // Kolkata never changes its clocks, so this borrows how Berlin reads the hour: the
    // second 02:30, at 01:30 UTC, looks the same as the first, at 00:30 UTC.
    const RealDate = Date;
    open(`${SHOP}&range=custom&from=2026-10-25T01:30Z&to=2026-10-25T04:00Z`);
    await hub.request("/api/lines");
    const second = Date.parse("2026-10-25T01:30Z");
    const shown = field("From").value;
    vi.stubGlobal(
      "Date",
      class extends RealDate {
        constructor(...args: [number | string] | []) {
          if (args[0] === shown) super(second - 3_600_000);
          else if (args.length) super(args[0]!);
          else super();
        }
      },
    );
    set("to", "2026-10-25T12:00");
    expect(bounds((await hub.request("/api/lines", 1)).url)).toEqual([
      "2026-10-25T01:30:00.000Z",
      "2026-10-25T06:31:00.000Z",
    ]);
  });

  test("the last date that a field takes has no end", async () => {
    open(`${SHOP}&range=custom&from=2026-12-17T01:00Z&to=2026-12-17T02:00Z`);
    await hub.request("/api/lines");
    set("to", "9999-12-31T23:59");
    expect((await hub.request("/api/lines", 1)).url.searchParams.get("end")).toBe(
      "9999-12-31T18:30:00.000Z",
    );
    open(`${SHOP}&range=custom&from=2026-12-17T01:00Z&to=9999-12-31T23:59Z`);
    const { url } = await hub.request("/api/lines", 2);
    expect(bounds(url)).toEqual(["2026-12-17T01:00:00.000Z", null]);
  });
});

describe("the range in the address", () => {
  test("a reload means the same choice from now", async () => {
    stopClock();
    open(`${SHOP}&range=15m`);
    expect(bounds((await hub.request("/api/lines")).url)[0]).toBe(
      "2026-12-18T12:47:00.000Z",
    );
    expect(chosen()).toBe("15m");
  });

  test("a reload keeps both ends of a custom range", async () => {
    open(`${SHOP}&range=custom&from=2026-12-17T01:00Z&to=2026-12-17T02:00Z`);
    expect(bounds((await hub.request("/api/lines")).url)).toEqual([
      "2026-12-17T01:00:00.000Z",
      "2026-12-17T02:01:00.000Z",
    ]);
    expect(field("From").value).toBe("2026-12-17T06:30");
  });

  test("a bad value falls back to Latest", async () => {
    open(`${SHOP}&range=yesterday`);
    expect(bounds((await hub.request("/api/lines")).url)).toEqual([null, null]);
    expect(chosen()).toBe("latest");
  });

  test("goes along to another container, with the start and the wrapping", async () => {
    stopClock();
    open("/");
    await hub.containers(["vps-1", "one"], ["vps-1", "two"]);
    fireEvent.click(await screen.findByRole("link", { name: "one" }));
    await choose("15 min");
    fireEvent.click(screen.getByRole("checkbox", { name: "Wrap lines" }));
    vi.setSystemTime(Date.parse("2026-12-18T14:30:00Z"));
    await vi.waitFor(() =>
      expect(
        screen.getByRole<HTMLInputElement>("checkbox", { name: "Wrap lines" }).checked,
      ).toBe(false),
    );
    const two = screen.getByRole("link", { name: "two" });
    expect(two.getAttribute("href")).toBe("/?host=vps-1&container=two&range=15m");
    fireEvent.click(two);
    expect(location.search).toBe("?host=vps-1&container=two&range=15m");
    const { url } = await hub.request("/api/lines", 2);
    expect(url.searchParams.get("container")).toBe("two");
    expect(bounds(url)[0]).toBe("2026-12-18T12:47:00.000Z");
    expect(
      screen.getByRole<HTMLInputElement>("checkbox", { name: "Wrap lines" }).checked,
    ).toBe(false);
  });

  test("Back goes to the previous container, not through the ranges", async () => {
    open("/");
    await hub.containers(["vps-1", "one"], ["vps-1", "two"]);
    fireEvent.click(await screen.findByRole("link", { name: "one" }));
    fireEvent.click(screen.getByRole("link", { name: "two" }));
    await choose("15 min");
    await choose("1 hour");
    await choose("24 hours");
    history.back();
    expect(await screen.findByRole("heading", { name: "one" })).toBeTruthy();
  });
});

describe("dates", () => {
  const days = () =>
    [...document.querySelectorAll("tr[data-day]")].map((r) => r.textContent);
  // In Kolkata the 18th ends at 18:30 UTC.
  const friday = (text: string) => line(text, { time: "2026-12-18T18:29:00.000000000Z" });
  const saturday = (text: string) =>
    line(text, { time: "2026-12-18T18:31:00.000000000Z" });

  test("have no row when every line is from today", async () => {
    stopClock("2026-12-18T18:29:30Z");
    open(SHOP);
    await hub.lines(0, [friday("b"), friday("a")]);
    await screen.findByText("a");
    expect(days()).toEqual([]);
    // Past midnight the same lines are yesterday's.
    vi.advanceTimersByTime(60_000);
    expect(days()).toEqual(["Friday 18 December 2026"]);
  });

  test("have a row at each change of day, today's too", async () => {
    stopClock("2026-12-18T19:00:00Z");
    open(SHOP);
    await hub.lines(0, [saturday("c"), friday("b"), friday("a")]);
    await screen.findByText("a");
    const order = [...document.querySelectorAll("tr[data-day], tr[data-line]")].map(
      (r) => r.lastElementChild!.textContent,
    );
    expect(order).toEqual([
      "Friday 18 December 2026",
      "a",
      "b",
      "Saturday 19 December 2026",
      "c",
    ]);
  });

  test("are not repeated by older lines of the same day", async () => {
    stopClock("2026-12-18T19:00:00Z");
    open(SHOP);
    await hub.lines(0, [saturday("c"), friday("b")], "1.1");
    await screen.findByText("b");
    fireEvent.click(older()!);
    await hub.lines(1, [friday("a")]);
    await screen.findByText("a");
    expect(days()).toEqual(["Friday 18 December 2026", "Saturday 19 December 2026"]);
    expect(document.querySelector("tr[data-day] + tr")!.textContent).toContain("a");
  });
});

describe("the footer", () => {
  // Kolkata never changes its clocks, so this test borrows the offsets of Berlin.
  test("names both zones when the clocks change between the lines", async () => {
    const change = Date.parse("2026-10-25T01:00:00Z");
    vi.spyOn(Date.prototype, "getTimezoneOffset").mockImplementation(function (
      this: Date,
    ) {
      return this.getTime() < change ? -120 : -60;
    });
    open(SHOP);
    await hub.lines(0, [
      line("after", { time: "2026-10-25T01:30:00.000000000Z" }),
      line("before", { time: "2026-10-25T00:30:00.000000000Z" }),
    ]);
    expect(await screen.findByText("Times are local (UTC+2, then UTC+1)")).toBeTruthy();
  });
});
