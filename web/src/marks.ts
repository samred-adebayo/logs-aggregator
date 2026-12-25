import { batch, createEffect, createMemo, createSignal, on, onCleanup } from "solid-js";

import { sameContainer } from "./address";
import { type Container, getErrorCounts } from "./api";
import type { Range } from "./time";

/**
 * The marks on the containers that logged errors since the reader last opened them. The
 * hub counts since one time for all containers, so the page adds up how its counts grow
 * and keeps the marks in the browser (docs/adr/0083).
 */

const KEY = "logs-aggregator.marks";
/** How often the hub is asked, in milliseconds. */
const EVERY = 30_000;
const HOUR = 3_600_000;

interface Entry {
  /** The hub's last number since `since`, or null while it has not given one. */
  count: number | null;
  /** What the list shows. */
  mark: number;
  /**
   * Set from the moment the container is opened until the hub gives a number that was
   * asked for after that. Random, so that an answer can tell which opening it is for.
   */
  seen?: number;
}

interface Saved {
  since: number;
  containers: Record<string, Entry>;
}

const keyOf = (c: Container) => JSON.stringify([c.host, c.container]);

const isCount = (n: unknown) => Number.isSafeInteger(n) && (n as number) >= 0;

const isEntry = (e: Partial<Entry> | null) =>
  typeof e === "object" &&
  e !== null &&
  (e.count === null || isCount(e.count)) &&
  isCount(e.mark) &&
  (e.seen === undefined || typeof e.seen === "number");

/** What was saved. What can't be read counts as none: a first visit. */
function parse(text: string | null): Saved {
  // The hub keeps counts at hand for the last 24 hours.
  const first = {
    since: Math.floor(Date.now() / HOUR) * HOUR - 24 * HOUR,
    containers: {},
  };
  try {
    const { since, containers } = JSON.parse(text!) as Saved;
    if (!isCount(since) || since > Date.now()) return first;
    const entries = Object.entries(containers).filter(([, e]) => isEntry(e));
    return { since, containers: Object.fromEntries(entries) };
  } catch {
    return first;
  }
}

/** The browser's storage, or this page's memory once the storage throws. */
function createStorage() {
  let text: string | null = null;
  let broken = false;
  return {
    load(): Saved {
      if (!broken) {
        try {
          text = localStorage.getItem(KEY);
        } catch {
          broken = true;
        }
      }
      return parse(text);
    },
    save(saved: Saved) {
      text = JSON.stringify(saved);
      if (broken) return;
      try {
        localStorage.setItem(KEY, text);
      } catch {
        broken = true;
      }
    },
  };
}

/** The mark after the hub's count has become `count`. A count that fell adds nothing. */
const grown = (entry: Entry | undefined, count: number) =>
  entry?.count === null || entry === undefined
    ? count
    : entry.mark + Math.max(0, count - entry.count);

export function createMarks(page: {
  containers: () => Container[] | undefined;
  /** The hub can't be asked: the login is in front, or the connection is lost. */
  away: () => boolean;
  chosen: () => Container | null;
  range: () => Range;
  live: () => boolean;
  /** Hears the containers that the hub named. */
  onContainers: (containers: Container[]) => void;
}) {
  const storage = createStorage();
  const [saved, setSaved] = createSignal(storage.load());
  /** The containers whose count the hub did not know at its last answer. */
  const [unknown, setUnknown] = createSignal(new Set<string>());
  const write = (now: Saved) => {
    storage.save(now);
    setSaved(now);
  };

  /** Clears a container's mark. What was logged up to the next count is seen. */
  const see = (c: Container) => {
    const now = storage.load();
    const count = now.containers[keyOf(c)]?.count ?? null;
    now.containers[keyOf(c)] = { count, mark: 0, seen: Math.random() };
    write(now);
  };

  const gone = new AbortController();
  onCleanup(() => gone.abort());

  /**
   * Asks for the counts since the saved start. Once that start is more than 12 hours
   * old, also since a newer one, to move it there.
   */
  const ask = async (before: Saved) => {
    const get = (since: number) => getErrorCounts(since, gone.signal);
    const hour = Math.floor(Date.now() / HOUR) * HOUR;
    const move = before.since < hour - 12 * HOUR;
    // The new start first: an error that arrives in between is then marked twice,
    // and not lost.
    const newer = move ? await get(hour - 6 * HOUR) : undefined;
    const old = await get(before.since);
    // The hub may no longer know the counts since an old start. The last 24 hours
    // then stand in for them.
    const unsure =
      newer?.every((c) => c.errors !== null) &&
      before.since < hour - 24 * HOUR &&
      old.some(
        (c) => c.errors === null && before.containers[keyOf(c)]?.seen === undefined,
      );
    const day = unsure ? await get(hour - 24 * HOUR) : [];
    return { start: hour - 6 * HOUR, newer, old, day };
  };

  const once = async () => {
    // What is followed is on the screen, so it is seen.
    const followed = page.live() ? page.chosen() : null;
    if (followed) see(followed);
    const before = storage.load();
    // Keeps the start of a first visit from changing with the hour.
    write(before);
    // A request that fails is dropped: the next one makes up for it.
    const answer = await ask(before).catch(() => undefined);
    if (!answer || gone.signal.aborted) return;

    // Read again: the reader, or another tab, may have changed it meanwhile.
    const now = storage.load();
    if (now.since !== before.since) return;
    const { start, newer, old, day } = answer;
    const olds = new Map(old.map((c) => [keyOf(c), c.errors]));
    const days = new Map(day.map((c) => [keyOf(c), c.errors]));
    const moved =
      newer !== undefined &&
      newer.every((c) => c.errors !== null) &&
      old.every(
        (c) =>
          c.errors !== null ||
          now.containers[keyOf(c)]?.seen !== undefined ||
          (days.get(keyOf(c)) ?? null) !== null,
      );
    const listed = moved ? newer : old;

    const containers = { ...now.containers };
    for (const c of listed) {
      const key = keyOf(c);
      const entry = now.containers[key];
      const count = c.errors;
      if (entry?.seen !== undefined) {
        // Only a number that was asked for after the opening starts the count again.
        if (entry.seen === before.containers[key]?.seen && count !== null) {
          containers[key] = { count, mark: 0 };
        }
      } else if (!moved) {
        containers[key] =
          count === null
            ? (entry ?? { count, mark: 0 })
            : { count, mark: grown(entry, count) };
      } else {
        // Null: the last 24 hours. Undefined: a container that just appeared.
        const was = olds.get(key);
        const mark =
          was === null
            ? Math.max(entry?.mark ?? 0, days.get(key)!)
            : grown(entry, was ?? count!);
        containers[key] = { count, mark };
      }
    }
    const names = new Set(listed.map(keyOf));
    for (const key of Object.keys(before.containers)) {
      if (!names.has(key)) delete containers[key];
    }
    batch(() => {
      write({ since: moved ? start : now.since, containers });
      setUnknown(new Set(listed.filter((c) => c.errors === null).map(keyOf)));
      page.onContainers(listed.map(({ host, container }) => ({ host, container })));
    });
  };

  const ready = createMemo(() => !!page.containers()?.length && !page.away());
  const may = () => ready() && !document.hidden;
  let running = false;
  let again = false;
  /** Checks now, or right after the check that is running. */
  const check = async () => {
    if (!may()) return;
    if (running) {
      again = true;
      return;
    }
    running = true;
    try {
      do {
        again = false;
        await once();
      } while (again && may() && !gone.signal.aborted);
    } finally {
      running = false;
    }
  };

  let open: Container | null = null;
  let following: Container | null = null;
  createEffect(
    on([page.chosen, page.range, page.live], ([chosen, , live]) => {
      const [was, left] = [open, following];
      open = chosen;
      following = live ? chosen : null;
      // What was followed counts as seen up to the moment it is left.
      if (left && !sameContainer(left, following)) see(left);
      if (chosen) see(chosen);
      if (chosen || was) void check();
    }),
  );
  createEffect(
    on(ready, (is) => {
      if (is) void check();
    }),
  );

  const clock = setInterval(() => void check(), EVERY);
  const onVisible = () => void check();
  const onStorage = (event: StorageEvent) => {
    if (event.key === KEY || event.key === null) setSaved(storage.load());
  };
  document.addEventListener("visibilitychange", onVisible);
  window.addEventListener("storage", onStorage);
  onCleanup(() => {
    clearInterval(clock);
    document.removeEventListener("visibilitychange", onVisible);
    window.removeEventListener("storage", onStorage);
  });

  return {
    /** A container's mark, or null when its errors are not known. */
    of: (c: Container): number | null => {
      const entry = saved().containers[keyOf(c)];
      if (!entry) return 0;
      return entry.count === null && unknown().has(keyOf(c)) ? null : entry.mark;
    },
  };
}
