import { batch, createSignal, onCleanup } from "solid-js";

import { type Search, sameContainer } from "./address";
import { type Line, searchLines } from "./api";
import type { Connection } from "./connection";
import { type Range, rangeQuery } from "./time";

/** One search as it was asked: the start of a preset stays for all its pages. */
export interface Asked extends Search {
  range: Range;
  /** Counts the searches, so that each gets a list of its own. */
  number: number;
}

const isSame = (a: Asked, query: Search, range: Range) =>
  a.text === query.text &&
  sameContainer(a.where, query.where) &&
  JSON.stringify(rangeQuery(a.range)) === JSON.stringify(rangeQuery(range));

/**
 * The search and its results. It outlives the screen that shows them, so Back from a
 * result's container finds them as they were. There is one search at a time: a new one
 * cancels the one before, and nothing that arrives for that one counts.
 */
export function createSearch(connection: Connection) {
  const [asked, setAsked] = createSignal<Asked>();
  /** Newest first. Undefined until the first answer. */
  const [lines, setLines] = createSignal<Line[]>();
  /** Where the search goes on, or null when the whole range was searched. */
  const [next, setNext] = createSignal<string | null>(null);
  const [loading, setLoading] = createSignal(false);
  const [error, setError] = createSignal<string>();
  /** The result whose container the reader went to. */
  let left: Line | undefined;
  let count = 0;

  let wanted = new AbortController();
  onCleanup(() => wanted.abort());

  /**
   * Reads the first page, or the one after those there are. `show` puts what came of it
   * on the screen.
   */
  const more = async (show = (change: () => void) => change()) => {
    const search = asked();
    if (!search || loading()) return;
    const { signal } = wanted;
    const cursor = lines() ? next() : null;
    batch(() => {
      setLoading(true);
      setError(undefined);
    });
    try {
      const page = await connection.run(
        () => searchLines(search.text, search.where, search.range, cursor, signal),
        signal,
      );
      if (signal.aborted) return;
      // eslint-disable-next-line solid/reactivity -- run at once, after a load
      show(() =>
        batch(() => {
          setLines([...(lines() ?? []), ...page.lines]);
          setNext(page.next);
          setLoading(false);
        }),
      );
    } catch (e) {
      if (signal.aborted) return;
      // eslint-disable-next-line solid/reactivity -- run at once, after a load
      show(() =>
        batch(() => {
          setError((e as Error).message);
          setLoading(false);
        }),
      );
    }
  };

  /**
   * Searches, unless this is the search there is already. `again` asks even then. An
   * empty text asks for nothing and drops the results.
   */
  const ask = (query: Search, range: Range, again = false) => {
    const before = asked();
    if (!again && before && isSame(before, query, range)) return;
    wanted.abort();
    wanted = new AbortController();
    left = undefined;
    batch(() => {
      setAsked(query.text ? { ...query, range, number: ++count } : undefined);
      setLines(undefined);
      setNext(null);
      setLoading(false);
      setError(undefined);
    });
    void more();
  };

  return {
    asked,
    lines,
    next,
    loading,
    error,
    ask,
    more,
    /** Notes the result that the reader leaves the list at. */
    leave: (line: Line) => (left = line),
    left: () => left,
  };
}

export type Results = ReturnType<typeof createSearch>;
