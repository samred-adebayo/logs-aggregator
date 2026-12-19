import { describe, expect, test } from "vite-plus/test";

import { clockTime, zoneName } from "./time";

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
