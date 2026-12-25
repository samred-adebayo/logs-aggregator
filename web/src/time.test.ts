import { afterEach, describe, expect, test, vi } from "vite-plus/test";

import {
  aroundText,
  clockTime,
  cursorTime,
  customRange,
  dayName,
  dayOf,
  fromField,
  LATEST,
  lastMinute,
  localTime,
  rangeFor,
  rangeQuery,
  readRange,
  sinceText,
  toField,
  withErrors,
  zoneName,
} from "./time";

afterEach(() => vi.useRealTimers());

// The tests run in Asia/Kolkata, UTC+5:30 (vite.config.ts).
describe("time", () => {
  test("shows a 9-digit UTC time in local time, to the millisecond", () => {
    expect(clockTime("2026-12-18T13:02:11.204000000Z")).toBe("18:32:11.204");
    expect(clockTime("2026-12-18T00:00:00.000000000Z")).toBe("05:30:00.000");
  });

  test("crosses midnight", () => {
    expect(clockTime("2026-12-18T20:15:09.007000000Z")).toBe("01:45:09.007");
  });

  test("cuts the digits after the millisecond, and never rounds up", () => {
    expect(clockTime("2026-12-18T13:02:11.999999999Z")).toBe("18:32:11.999");
    expect(clockTime("2026-12-18T13:02:11.000000001Z")).toBe("18:32:11.000");
  });

  test("names the local zone as an offset from UTC", () => {
    expect(zoneName("2026-12-18T13:02:11.204000000Z")).toBe("UTC+5:30");
  });
});

// 18:32 on Friday in Kolkata.
const NOW = "2026-12-18T13:02:40.500Z";
const MINUTE = 60_000;
const at = (time: string) => Date.parse(time);

describe("days", () => {
  test("are local days, not UTC ones", () => {
    expect(dayOf("2026-12-18T18:29:59.999999999Z")).toBe("2026-12-18");
    expect(dayOf("2026-12-18T18:30:00.000000000Z")).toBe("2026-12-19");
    expect(dayName("2026-12-18T18:29:59.999999999Z")).toBe("Friday 18 December 2026");
    expect(dayName("2026-12-18T18:30:00.000000000Z")).toBe("Saturday 19 December 2026");
    expect(localTime("2026-12-18T18:30:00.000000000Z")).toBe("2026-12-19 00:00:00.000");
  });
});

describe("ranges", () => {
  test("a preset starts on the whole minute that its text names", () => {
    vi.useFakeTimers({ now: at(NOW) });
    expect(rangeFor("latest")).toEqual({ choice: "latest" });
    expect(rangeFor("15m")).toEqual({ choice: "15m", start: at("2026-12-18T12:47:00Z") });
    expect(rangeFor("1h")).toEqual({ choice: "1h", start: at("2026-12-18T12:02:00Z") });
    expect(rangeFor("24h")).toEqual({ choice: "24h", start: at("2026-12-17T13:02:00Z") });
    expect(sinceText(rangeFor("15m").start!, dayOf())).toBe("Since 18:17");
    expect(sinceText(rangeFor("24h").start!, dayOf())).toBe("Since 17 Dec, 18:32");
  });

  test("custom begins as the last hour, with this minute in it", () => {
    vi.useFakeTimers({ now: at(NOW) });
    const range = rangeFor("custom");
    expect(range.start).toBe(at("2026-12-18T12:02:00Z"));
    expect(range.end).toBe(at("2026-12-18T13:03:00Z"));
    expect(toField(range.start!)).toBe("2026-12-18T17:32");
    expect(toField(lastMinute(range))).toBe("2026-12-18T18:32");
    expect(fromField("2026-12-18T18:32")).toBe(lastMinute(range));
    expect(fromField("")).toBeNaN();
  });

  test("a field never gives a time past the year 9999", () => {
    vi.stubEnv("TZ", "America/New_York");
    try {
      const last = Date.UTC(9999, 11, 31, 23, 59);
      // 04:59 UTC on 1 January 10000.
      expect(fromField("9999-12-31T23:59")).toBe(last);
      expect(fromField("9999-12-31T18:58")).toBe(last - MINUTE);
      const range = customRange(
        fromField("9999-12-31T22:00"),
        fromField("9999-12-31T23:59"),
      );
      expect(readRange(new URLSearchParams(rangeQuery(range)))).toEqual(range);
    } finally {
      vi.unstubAllEnvs();
    }
  });

  test("go to the address and back", () => {
    vi.useFakeTimers({ now: at(NOW) });
    const custom = customRange(at("2026-12-17T01:00:00Z"), at("2026-12-17T01:00:00Z"));
    for (const range of [LATEST, rangeFor("15m"), rangeFor("24h"), custom]) {
      expect(readRange(new URLSearchParams(rangeQuery(range)))).toEqual(range);
    }
    expect(rangeQuery(custom)).toEqual({
      range: "custom",
      from: "2026-12-17T01:00Z",
      to: "2026-12-17T01:00Z",
    });
  });

  test.each([
    "range=2h",
    "range=toString",
    "range=custom",
    "range=custom&from=2026-12-17T01:00Z",
    "range=custom&from=2026-12-17T01:01Z&to=2026-12-17T01:00Z",
    "range=custom&from=yesterday&to=2026-12-17T01:00Z",
    "range=custom&from=2026-02-30T01:00Z&to=2026-12-17T01:00Z",
  ])("a bad value in the address means Latest: %s", (query) => {
    expect(readRange(new URLSearchParams(query))).toBe(LATEST);
  });
});

describe("around a line", () => {
  const read = (query: string) => readRange(new URLSearchParams(query));
  const at = "1796565600123456789.41";

  test("survives the address", () => {
    const range = { choice: "around" as const, at };
    expect(rangeQuery(range)).toEqual({ range: "around", at });
    expect(read(new URLSearchParams(rangeQuery(range)).toString())).toEqual(range);
  });

  test("means Latest when the place is not a cursor", () => {
    for (const bad of ["", "1", "1.0", "a.b", "1.2.3", "1.-1"]) {
      expect(read(`range=around&at=${bad}`)).toBe(LATEST);
    }
    expect(read("range=around")).toBe(LATEST);
  });

  test("the time inside a cursor is cut from its digits", () => {
    // As a number, these nanoseconds would round up to the next millisecond.
    expect(cursorTime("1796565600123999999.41")).toBe(1796565600123);
    expect(cursorTime("5.1")).toBe(0);
  });

  test("names the day and the minute", () => {
    expect(aroundText(Date.parse("2026-12-18T08:32:40Z"))).toBe("Around 18 Dec, 14:02");
  });
});

describe("only errors, in a range and in the address", () => {
  const read = (query: string) => readRange(new URLSearchParams(query));
  const from = "2026-12-17T01:00Z";
  const to = "2026-12-17T02:00Z";

  test.each([
    ["", { errors: "only" }],
    ["range=15m", { range: "15m", errors: "only" }],
    ["range=1h", { range: "1h", errors: "only" }],
    ["range=24h", { range: "24h", errors: "only" }],
    [`range=custom&from=${from}&to=${to}`, { range: "custom", from, to, errors: "only" }],
  ])("is read and written with %j", (range, written) => {
    vi.useFakeTimers({ now: at(NOW) });
    const got = read(`${range}&errors=only`);
    expect(got.onlyErrors).toBe(true);
    expect(rangeQuery(got)).toEqual(written);
    expect(rangeQuery(withErrors(got, false))).not.toHaveProperty("errors");
    expect(rangeQuery(withErrors(withErrors(got, false), true))).toEqual(written);
  });

  test("anything but “only” is ignored, and Latest stays the same object", () => {
    expect(read("errors=all")).toBe(LATEST);
    expect(read("errors=")).toBe(LATEST);
    expect(read("")).toBe(LATEST);
    expect(withErrors(withErrors(LATEST, true), false)).toBe(LATEST);
  });

  test("around a line never has it, and switching it on goes to the latest", () => {
    const around = read("range=around&at=5.1&errors=only");
    expect(around).toEqual({ choice: "around", at: "5.1" });
    expect(withErrors(around, true)).toEqual({ choice: "latest", onlyErrors: true });
    expect(withErrors(around, false)).toEqual(around);
  });

  test("keeps the start and the end", () => {
    const range = customRange(Date.parse(from), Date.parse(to));
    expect(withErrors(range, true)).toEqual({ ...range, onlyErrors: true });
  });
});
