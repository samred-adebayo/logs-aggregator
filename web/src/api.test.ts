import { afterEach, beforeEach, describe, expect, test, vi } from "vite-plus/test";

import {
  getContainers,
  getErrorCounts,
  getLinesAround,
  getNewerLines,
  getNewestLines,
  type News,
  NoAnswerError,
  openLive,
  searchLines,
  SilentError,
} from "./api";
import { customRange, LATEST, type Range } from "./time";

function answer(body: string, status = 200) {
  const fake = vi.fn<(url: string, init?: RequestInit) => Promise<Response>>(() =>
    Promise.resolve(new Response(body, { status })),
  );
  vi.stubGlobal("fetch", fake);
  return fake;
}

afterEach(() => vi.unstubAllGlobals());

/** Says, once called, whether every "abort" listener put on the signal was taken off. */
function listeners(signal: AbortSignal) {
  const added = vi.spyOn(signal, "addEventListener");
  const removed = vi.spyOn(signal, "removeEventListener");
  return () => {
    const put = added.mock.calls.filter(([type]) => type === "abort");
    expect(put.length).toBeGreaterThan(0);
    for (const [, listener] of put) {
      expect(removed).toHaveBeenCalledWith("abort", listener);
    }
  };
}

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

  test("asks for the error counts of all containers since a time", async () => {
    const containers = [
      { host: "vps-1", container: "web", errors: 3 },
      { host: "", container: "db", errors: null },
    ];
    const fake = answer(JSON.stringify({ containers }));
    const since = Date.parse("2026-12-18T12:00:00Z");
    expect(await getErrorCounts(since)).toEqual(containers);
    const url = new URL(fake.mock.calls[0]![0], "http://hub");
    expect(url.pathname).toBe("/api/containers");
    expect(Object.fromEntries(url.searchParams)).toEqual({
      errors_since: "2026-12-18T12:00:00.000Z",
    });
  });

  test("asks for errors only, in a container's lines and in a search", async () => {
    const fake = answer('{"lines":[],"next":null}');
    const range: Range = {
      choice: "15m",
      start: Date.parse("2026-12-18T12:47:00Z"),
      onlyErrors: true,
    };
    await getNewestLines({ host: "", container: "web" }, range, "5.1");
    fake.mockImplementation(async () => new Response('{"lines":[],"next":null}'));
    await searchLines("boom", null, range, null);
    expect(fake.mock.calls).toHaveLength(2);
    for (const [url] of fake.mock.calls) {
      const query = new URL(url, "http://hub").searchParams;
      expect(query.get("errors")).toBe("only");
      expect(query.get("start")).toBe("2026-12-18T12:47:00.000Z");
    }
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

  test("takes its abort listener off again after an answer", async () => {
    answer('{"containers":[]}');
    const cancel = new AbortController();
    const allRemoved = listeners(cancel.signal);
    await getContainers(cancel.signal);
    allRemoved();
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

    test("is a kind of its own only when nothing at all was heard", async () => {
      const failure = () => getContainers().catch((e: unknown) => e);
      vi.stubGlobal("fetch", (_: string, init: RequestInit) => silent(init.signal!));
      const unheard = failure();
      await vi.advanceTimersByTimeAsync(15_000);
      expect(await unheard).toBeInstanceOf(SilentError);

      const sent = slowly();
      const stalled = failure();
      await vi.advanceTimersByTimeAsync(0);
      sent('{"containers":');
      await vi.advanceTimersByTimeAsync(15_000);
      const others = [await stalled];
      vi.stubGlobal("fetch", () => Promise.reject(new TypeError("Failed to fetch")));
      others.push(await failure());
      answer("<html>Bad gateway</html>", 502);
      others.push(await failure());
      for (const error of others) {
        expect(error).toBeInstanceOf(NoAnswerError);
        expect(error).not.toBeInstanceOf(SilentError);
      }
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

    test.each([
      ["the containers", () => getContainers()],
      [
        "a page of lines",
        () => getNewestLines({ host: "", container: "web" }, LATEST, null),
      ],
    ])("%s that trickles in is given up after 5 minutes", async (_, make) => {
      const sent = slowly();
      const ended = vi.fn<(error: unknown) => void>();
      const request = make().catch(ended);
      for (let at = 10_000; at <= 290_000; at += 10_000) {
        await vi.advanceTimersByTimeAsync(10_000);
        sent(" ");
      }
      await vi.advanceTimersByTimeAsync(9_999);
      expect(ended).not.toHaveBeenCalled();
      await vi.advanceTimersByTimeAsync(1);
      expect(ended).toHaveBeenCalled();
      await request;
      expect(ended.mock.calls[0]![0]).toBeInstanceOf(NoAnswerError);
      expect(vi.getTimerCount()).toBe(0);
    });

    test("but a long answer may take minutes", async () => {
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

describe("a live stream", () => {
  /** A hub with one stream, sent by hand. The stream pays no heed to the abort. */
  const streaming = (status = 200) => {
    let out: ReadableStreamDefaultController<Uint8Array>;
    const body = new ReadableStream<Uint8Array>({ start: (c) => void (out = c) });
    vi.stubGlobal("fetch", (url: string) =>
      Promise.resolve(
        url === "/api/session"
          ? Response.json({ password: false, logged_in: true, expired: false })
          : new Response(body, { status }),
      ),
    );
    return {
      /** Sends the events in one piece. */
      send: (...events: Uint8Array[]) =>
        out.enqueue(new Uint8Array(events.flatMap((bytes) => [...bytes]))),
      end: () => out.close(),
    };
  };
  /** An event as the hub writes it. */
  const eventBytes = (event: string, data: unknown) =>
    new TextEncoder().encode(`event: ${event}\ndata: ${JSON.stringify(data)}\n\n`);
  const ready = eventBytes("ready", { position: "run.1" });
  const lines = (position: string) => eventBytes("lines", { position, lines: [] });
  const open = (hear: (news: News) => void, cancel = new AbortController()) =>
    openLive({ host: "", container: "web" }, "run.1", hear, cancel.signal);

  test("is not one when the status says so, whatever the body holds", async () => {
    const stream = streaming(502);
    stream.send(ready, lines("run.2"));
    stream.end();
    const hear = vi.fn<(news: News) => void>();
    await expect(open(hear)).rejects.toBeInstanceOf(NoAnswerError);
    expect(hear).not.toHaveBeenCalled();
  });

  test("says nothing more once closed, also within one piece", async () => {
    const stream = streaming();
    stream.send(ready);
    const cancel = new AbortController();
    const hear = vi.fn<(news: News) => void>(() => cancel.abort());
    const { cut } = await open(hear, cancel);
    stream.send(lines("run.2"), lines("run.3"));
    stream.end();
    await cut;
    expect(hear.mock.calls.map(([news]) => news.position)).toEqual(["run.2"]);
  });

  test("says nothing of a piece that arrives after closing, and ends", async () => {
    const stream = streaming();
    stream.send(ready);
    const cancel = new AbortController();
    const hear = vi.fn<(news: News) => void>();
    const { cut } = await open(hear, cancel);
    cancel.abort();
    stream.send(lines("run.2"));
    await cut;
    expect(hear).not.toHaveBeenCalled();
  });

  test("goes on after a mistake in the page", async () => {
    const stream = streaming();
    stream.send(ready);
    const mistake = new Error("a mistake in the page");
    const report = vi.fn<(error: unknown) => void>();
    vi.stubGlobal("reportError", report);
    const hear = vi.fn<(news: News) => void>().mockImplementationOnce(() => {
      throw mistake;
    });
    const { cut } = await open(hear);
    const ended = vi.fn<() => void>();
    void cut.then(ended, ended);
    stream.send(lines("run.2"), lines("run.3"));
    await vi.waitFor(() => expect(hear).toHaveBeenCalledTimes(2));
    expect(report).toHaveBeenCalledWith(mistake);
    await new Promise((done) => setTimeout(done));
    expect(ended).not.toHaveBeenCalled();
    stream.end();
    await cut;
  });

  test("takes its abort listener off again when the hub ends it", async () => {
    const stream = streaming();
    stream.send(ready);
    const cancel = new AbortController();
    const allRemoved = listeners(cancel.signal);
    const { cut } = await open(() => {}, cancel);
    stream.end();
    await cut;
    allRemoved();
  });
});

describe("search and the lines around one", () => {
  const empty = '{"lines":[],"next":null,"position":"run.1"}';
  const sent = (url: string) =>
    Object.fromEntries(new URL(url, "http://hub").searchParams);

  test("a search sends the text as typed, and no container when it is all", async () => {
    const fake = answer(empty);
    await searchLines("a&b %2B + c ", null, LATEST, null);
    expect(sent(fake.mock.calls[0]![0])).toEqual({
      text: "a&b %2B + c ",
      order: "newest",
      limit: "100",
    });
  });

  test("a search in one container sends it, the bounds and the cursor", async () => {
    const fake = answer(empty);
    const start = Date.parse("2026-12-18T12:47:00Z");
    await searchLines(
      "x",
      { host: "vps-1", container: "web" },
      { choice: "1h", start },
      "1796565600000000001.42",
    );
    expect(sent(fake.mock.calls[0]![0])).toEqual({
      text: "x",
      host: "vps-1",
      container: "web",
      start: "2026-12-18T12:47:00.000Z",
      order: "newest",
      limit: "100",
      cursor: "1796565600000000001.42",
    });
  });

  test("a search leaves out an empty host", async () => {
    const fake = answer(empty);
    await searchLines("x", { host: "", container: "web" }, LATEST, null);
    expect(sent(fake.mock.calls[0]![0])).not.toHaveProperty("host");
  });

  test("newer lines are asked for oldest first from the cursor", async () => {
    const fake = answer(empty);
    await getNewerLines({ host: "", container: "web" }, "1796565600000000001.42");
    expect(sent(fake.mock.calls[0]![0])).toEqual({
      container: "web",
      order: "oldest",
      limit: "500",
      cursor: "1796565600000000001.42",
    });
  });

  test("around a line asks from just past it, keeping every digit", async () => {
    const at = "1796565600123456789.41";
    const line = (cursor: string) => ({ cursor });
    const fake = vi.fn((url: string) => {
      const older = url.includes("order=newest");
      return Promise.resolve(
        Response.json({
          lines: older ? [line(at), line("older")] : [line("newer"), line("newest")],
          next: older ? "older" : "newest",
          position: older ? "run.1" : "run.2",
        }),
      );
    });
    vi.stubGlobal("fetch", fake);
    const found = await getLinesAround({ host: "vps-1", container: "web" }, at);
    const queries = fake.mock.calls.map(([url]) => sent(url));
    expect(queries).toEqual([
      {
        host: "vps-1",
        container: "web",
        order: "newest",
        limit: "250",
        cursor: "1796565600123456789.42",
      },
      { host: "vps-1", container: "web", order: "oldest", limit: "250", cursor: at },
    ]);
    // Newest first, as every page is.
    expect(found.lines.map((l) => l.cursor)).toEqual(["newest", "newer", at, "older"]);
    expect([found.next, found.newer, found.position]).toEqual([
      "older",
      "newest",
      "run.1",
    ]);
  });
});
