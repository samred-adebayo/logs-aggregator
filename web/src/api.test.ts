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
    answer("<html>Not found</html>", 404);
    await expect(getContainers()).rejects.toThrow("The hub answered with status 404.");
    answer("<html>hello</html>", 200);
    await expect(getContainers()).rejects.toThrow("The hub's answer could not be read.");
  });

  test("says so when the hub cannot be reached", async () => {
    vi.stubGlobal("fetch", () => Promise.reject(new TypeError("Failed to fetch")));
    await expect(getContainers()).rejects.toThrow("The hub could not be reached.");
  });

  test.each([502, 503, 504, 520, 525, 530])(
    "a gateway's %i for a hub that is down counts as no answer",
    async (status) => {
      for (const body of ["<html>Bad gateway</html>", "", '{"title":"Bad gateway"}']) {
        answer(body, status);
        const error = await getContainers().catch((e: unknown) => e);
        expect(error).toBeInstanceOf(NoAnswerError);
        expect((error as Error).message).toBe("The hub could not be reached.");
      }
    },
  );

  test.each([
    [500, "<html>Oops</html>", "The hub answered with status 500."],
    [501, "", "The hub answered with status 501."],
    [505, "", "The hub answered with status 505."],
    [519, "", "The hub answered with status 519."],
    [531, "", "The hub answered with status 531."],
    [500, '{"error":"internal error"}', "internal error"],
    [503, '{"error":"too busy"}', "too busy"],
  ])("any other error stays one: %i %s", async (status, body, message) => {
    answer(body, status);
    const error = await getContainers().catch((e: unknown) => e);
    expect(error).not.toBeInstanceOf(NoAnswerError);
    expect((error as Error).message).toBe(message);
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

    /** An answer that the test sends piece by piece, and ends with null. */
    const slowly = () => {
      let out: ReadableStreamDefaultController<Uint8Array>;
      vi.stubGlobal("fetch", async (_: string, init: RequestInit) => {
        init.signal!.addEventListener("abort", () => out.error(init.signal!.reason));
        return new Response(new ReadableStream({ start: (c) => void (out = c) }));
      });
      return (piece: string | null) =>
        piece === null ? out.close() : out.enqueue(new TextEncoder().encode(piece));
    };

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
      const sent = slowly();
      const ended = vi.fn<(error: unknown) => void>();
      const request = getContainers().catch(ended);
      await vi.advanceTimersByTimeAsync(10_000);
      sent('{"containers":');
      await vi.advanceTimersByTimeAsync(14_999);
      expect(ended).not.toHaveBeenCalled();
      await vi.advanceTimersByTimeAsync(1);
      await request;
      expect(ended.mock.calls[0]![0]).toBeInstanceOf(NoAnswerError);
    });

    test("but a long answer may take its time while it keeps coming", async () => {
      const sent = slowly();
      const request = getNewestLines({ host: "", container: "web" }, LATEST, null);
      const text = "x".repeat(4_000_000);
      const body = JSON.stringify({ lines: [{ text }], next: null, position: "run.1" });
      for (let i = 0; i < body.length; i += 50_000) {
        sent(body.slice(i, i + 50_000));
        await vi.advanceTimersByTimeAsync(1000);
      }
      sent(null);
      expect((await request).lines[0]!.text === text).toBe(true);
      expect(vi.getTimerCount()).toBe(0);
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
