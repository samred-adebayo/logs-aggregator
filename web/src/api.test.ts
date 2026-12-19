import { afterEach, describe, expect, test, vi } from "vite-plus/test";

import { getContainers, getNewestLines } from "./api";
import { customRange, LATEST, type Range } from "./time";

function answer(body: string, status = 200) {
  const fake = vi.fn<(url: string, init?: RequestInit) => Promise<Response>>(() =>
    Promise.resolve(new Response(body, { status })),
  );
  vi.stubGlobal("fetch", fake);
  return fake;
}

afterEach(() => vi.unstubAllGlobals());

describe("api", () => {
  test("asks for the newest 500 lines, with every value encoded", async () => {
    const fake = answer('{"lines":[],"next":null}');
    await getNewestLines({ host: "a&b=c", container: "web+1 é" }, LATEST, null);
    const url = new URL(fake.mock.calls[0]![0], "http://hub");
    expect(url.pathname).toBe("/api/lines");
    expect(Object.fromEntries(url.searchParams)).toEqual({
      host: "a&b=c",
      container: "web+1 é",
      order: "newest",
      limit: "500",
    });
  });

  test("sends the cursor as given, and leaves out an empty host", async () => {
    const fake = answer('{"lines":[],"next":null}');
    await getNewestLines(
      { host: "", container: "web" },
      LATEST,
      "1796565600000000001.42",
    );
    const query = new URL(fake.mock.calls[0]![0], "http://hub").searchParams;
    expect(query.get("cursor")).toBe("1796565600000000001.42");
    expect(query.has("host")).toBe(false);
  });

  test("sends only the bounds that a range has, in UTC", async () => {
    const fake = answer('{"lines":[],"next":null}');
    const start = Date.parse("2026-12-18T12:47:00Z");
    const sent = async (range: Range) => {
      fake.mockImplementation(async () => new Response('{"lines":[],"next":null}'));
      await getNewestLines({ host: "", container: "web" }, range, null);
      const query = new URL(fake.mock.lastCall![0], "http://hub").searchParams;
      return [query.get("start"), query.get("end")];
    };
    expect(await sent({ choice: "15m", start })).toEqual([
      "2026-12-18T12:47:00.000Z",
      null,
    ]);
    expect(await sent(customRange(start, start))).toEqual([
      "2026-12-18T12:47:00.000Z",
      "2026-12-18T12:48:00.000Z",
    ]);
  });

  test("reports the API's own message", async () => {
    answer('{"error":"cursor is not one this API gave"}', 400);
    await expect(getContainers()).rejects.toThrow("cursor is not one this API gave");
  });

  test("reports a plain message when the answer is not the API's", async () => {
    answer("<html>Bad gateway</html>", 502);
    await expect(getContainers()).rejects.toThrow("The hub answered with status 502.");
    answer("<html>hello</html>", 200);
    await expect(getContainers()).rejects.toThrow("The hub's answer could not be read.");
  });

  test("says so when the hub cannot be reached", async () => {
    vi.stubGlobal("fetch", () => Promise.reject(new TypeError("Failed to fetch")));
    await expect(getContainers()).rejects.toThrow("The hub could not be reached.");
  });
});
