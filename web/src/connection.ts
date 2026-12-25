import { createSignal, onCleanup } from "solid-js";

import { LoggedOutError, NoAnswerError, SilentError } from "./api";

/** Seconds to wait before each new try. The last one repeats. */
const WAITS = [2, 4, 8, 16, 30];

export interface Connection {
  /**
   * Makes a request, again and again while the hub does not answer at all, and once more
   * after a login if the hub wants one. It ends with the hub's answer, which can be an
   * error, or when `signal` is aborted.
   */
  run: <T>(ask: () => Promise<T>, signal: AbortSignal) => Promise<T>;
  /**
   * Whether the hub is taken to be gone: a request got no answer and still needs one.
   * One that only heard nothing does not count while a stream is connected.
   */
  lost: () => boolean;
  /** Counts a connected stream, until the function that this returns is called. */
  streaming: () => () => void;
  /** Seconds until the next try, or 0 while one is on its way. */
  seconds: () => number;
  tryNow: () => void;
  /** Whether the hub wants a login. The requests it refused wait for it. */
  locked: () => boolean;
  /** Says that this browser is not logged in. */
  lock: () => void;
  /** Says that it is now. */
  unlock: () => void;
}

/** How a request that waits goes on, or gives up. */
interface Waiting {
  goOn: () => void;
  giveUp: () => void;
}

/**
 * Watches over the page's requests. When one made through `run` gets no answer, the page
 * takes the hub to be gone; while the page follows, its stream is such a request
 * (`live.ts`). Silence alone is not enough while a stream is connected: the hub is there,
 * and the request may only wait for one of the browser's few connections. Every request
 * without an answer waits here, and all are made again together. The request for the
 * error counts is not one of them: the next one makes up for it (`marks.ts`).
 */
export function createConnection(): Connection {
  // The two ways to get no answer: nothing was heard in time, or any other.
  const [silent, setSilent] = createSignal(false);
  const [failing, setFailing] = createSignal(false);
  const [streams, setStreams] = createSignal(0);
  const lost = () => failing() || (silent() && streams() === 0);
  const streaming = () => {
    setStreams((n) => n + 1);
    return () => void setStreams((n) => n - 1);
  };
  const [seconds, setSeconds] = createSignal(0);
  /** The requests without an answer, one that is on its way again too. */
  const failed = new Set<object>();
  /** Those that wait for the next try. */
  const waiting = new Map<object, Waiting>();
  let tries = 0;
  let clock: ReturnType<typeof setInterval> | undefined;

  const [locked, setLocked] = createSignal(false);
  /** The requests that wait for a login. */
  const refused = new Map<object, Waiting>();
  let logins = 0;
  const unlock = () => {
    logins++;
    setLocked(false);
    const all = [...refused.values()];
    refused.clear();
    for (const { goOn } of all) goOn();
  };

  const stopClock = () => {
    clearInterval(clock);
    clock = undefined;
  };
  onCleanup(stopClock);

  const tryNow = () => {
    stopClock();
    setSeconds(0);
    const all = [...waiting.values()];
    waiting.clear();
    for (const { goOn } of all) goOn();
  };
  const startClock = () => {
    if (clock !== undefined) return;
    // While the hub is not taken to be gone, the waits stay short.
    const gone = lost();
    const wait = WAITS[gone ? Math.min(tries, WAITS.length - 1) : 0]!;
    // By the time of day: browsers slow down the timers of a tab in the background.
    const due = Date.now() + wait * 1000;
    setSeconds(wait);
    clock = setInterval(() => {
      const left = Math.ceil((due - Date.now()) / 1000);
      if (left > 0) setSeconds(left);
      else {
        // Only after a wait that was sat out: “Try now” must not make the next one longer.
        if (gone) tries++;
        tryNow();
      }
    }, 1000);
  };
  /** The hub answered something, or nobody wants an answer any more. */
  const reset = () => {
    tries = 0;
    setSilent(false);
    setFailing(false);
    tryNow();
  };

  const run: Connection["run"] = async (ask, signal) => {
    const request = {};
    const onAbort = () => {
      const { giveUp } = waiting.get(request) ?? refused.get(request) ?? {};
      waiting.delete(request);
      refused.delete(request);
      giveUp?.();
      if (failed.delete(request) && failed.size === 0) reset();
    };
    /** Until something in `where` lets this request go on. */
    const wait = (where: Map<object, Waiting>) =>
      new Promise<void>((goOn, stop) => {
        where.set(request, { goOn, giveUp: () => stop(signal.reason as Error) });
      });
    signal.addEventListener("abort", onAbort);
    try {
      for (;;) {
        const before = logins;
        let quiet = false;
        try {
          const answer = await ask();
          if (!signal.aborted) reset();
          return answer;
        } catch (error) {
          if (signal.aborted) throw error;
          if (error instanceof LoggedOutError) {
            // The hub did answer, so the connection is not lost.
            failed.delete(request);
            reset();
            // A login that came while this was on its way counts for it too.
            if (before === logins) {
              setLocked(true);
              await wait(refused);
            }
            continue;
          }
          if (!(error instanceof NoAnswerError)) {
            reset();
            throw error;
          }
          quiet = error instanceof SilentError;
        }
        failed.add(request);
        (quiet ? setSilent : setFailing)(true);
        const turn = wait(waiting);
        startClock();
        await turn;
      }
    } finally {
      signal.removeEventListener("abort", onAbort);
      failed.delete(request);
    }
  };

  const lock = () => setLocked(true);
  return { run, lost, streaming, seconds, tryNow, locked, lock, unlock };
}
