import { createSignal, onCleanup } from "solid-js";

import { NoAnswerError } from "./api";

/** Seconds to wait before each new try. The last one repeats. */
const WAITS = [2, 4, 8, 16, 30];

export interface Connection {
  /**
   * Makes a request, again and again while the hub does not answer at all. It ends with
   * the hub's answer, which can be an error, or when `signal` is aborted.
   */
  run: <T>(ask: () => Promise<T>, signal: AbortSignal) => Promise<T>;
  /** Whether a request got no answer and still needs one. */
  lost: () => boolean;
  /** Seconds until the next try, or 0 while one is on its way. */
  seconds: () => number;
  tryNow: () => void;
}

/**
 * Watches over the page's requests. The page has no open line to the hub, so it only
 * notices that the hub is gone when a request gets no answer. Every such request waits
 * here, and all of them are made again together.
 */
export function createConnection(): Connection {
  const [lost, setLost] = createSignal(false);
  const [seconds, setSeconds] = createSignal(0);
  /** The requests without an answer, one that is on its way again too. */
  const failed = new Set<object>();
  /** Those that wait for the next try, and how each goes on or gives up. */
  const waiting = new Map<object, { goOn: () => void; giveUp: () => void }>();
  let tries = 0;
  let clock: ReturnType<typeof setInterval> | undefined;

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
    const wait = WAITS[Math.min(tries++, WAITS.length - 1)]!;
    // By the time of day: browsers slow down the timers of a tab in the background.
    const due = Date.now() + wait * 1000;
    setSeconds(wait);
    clock = setInterval(() => {
      const left = Math.ceil((due - Date.now()) / 1000);
      if (left > 0) setSeconds(left);
      else tryNow();
    }, 1000);
  };
  /** The hub answered something, or nobody wants an answer any more. */
  const reset = () => {
    tries = 0;
    setLost(false);
    tryNow();
  };

  const run: Connection["run"] = async (ask, signal) => {
    const request = {};
    const onAbort = () => {
      const { giveUp } = waiting.get(request) ?? {};
      waiting.delete(request);
      giveUp?.();
      if (failed.delete(request) && failed.size === 0) reset();
    };
    signal.addEventListener("abort", onAbort);
    try {
      for (;;) {
        try {
          const answer = await ask();
          if (!signal.aborted) reset();
          return answer;
        } catch (error) {
          if (signal.aborted) throw error;
          if (!(error instanceof NoAnswerError)) {
            reset();
            throw error;
          }
        }
        failed.add(request);
        setLost(true);
        await new Promise<void>((goOn, stop) => {
          waiting.set(request, { goOn, giveUp: () => stop(signal.reason as Error) });
          startClock();
        });
      }
    } finally {
      signal.removeEventListener("abort", onAbort);
      failed.delete(request);
    }
  };

  return { run, lost, seconds, tryNow };
}
