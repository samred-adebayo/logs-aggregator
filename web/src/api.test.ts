import { afterEach, beforeEach, describe, expect, test, vi } from "vite-plus/test";

import { getContainers, getNewestLines, NoAnswerError } from "./api";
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

  describe("a hub that accepts the request and then says nothing", () => {
    beforeEach(() => {
      vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    });
    afterEach(() => vi.useRealTimers());
    /** Like the browser's, it ends only when its signal is aborted. */
    const silent = (signal: AbortSignal) =>
      new Promise<never>((_, fail) => {
        signal.addEventListener("abort", () => fail(signal.reason as Error));
      });

    test("counts as no answer after 15 seconds", async () => {
      vi.stubGlobal("fetch", (_: string, init: RequestInit) => silent(init.signal!));
      const ended = vi.fn<(error: unknown) => void>();
      const request = getContainers().catch(ended);
      await vi.advanceTimersByTimeAsync(14_999);
      expect(ended).not.toHaveBeenCalled();
      await vi.advanceTimersByTimeAsync(1);
      await request;
      expect(ended.mock.calls[0]![0]).toBeInstanceOf(NoAnswerError);
    });

    test("also when it stops halfway through its answer", async () => {
      vi.stubGlobal("fetch", async (_: string, init: RequestInit) => ({
        ok: true,
        json: () => silent(init.signal!),
      }));
      const request = expect(getContainers()).rejects.toBeInstanceOf(NoAnswerError);
      await vi.advanceTimersByTimeAsync(15_000);
      await request;
    });

    test("a cancelled request ends at once, and is not a missing answer", async () => {
      vi.stubGlobal("fetch", (_: string, init: RequestInit) => silent(init.signal!));
      const cancel = new AbortController();
      const request = getContainers(cancel.signal).catch((error: unknown) => error);
      cancel.abort();
      const error = await request;
      expect(error).toBe(cancel.signal.reason);
      expect(error).not.toBeInstanceOf(NoAnswerError);
      expect(vi.getTimerCount()).toBe(0);
    });
  });
});
