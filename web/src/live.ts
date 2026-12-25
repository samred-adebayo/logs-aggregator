import { type Container, type Line, type News, openLive, whyCut } from "./api";
import type { Connection } from "./connection";

/** How many lines the page keeps while it follows. A longer list gets slow. */
export const KEEP = 5000;

/** A stream that was cut sooner than this is not opened again at once. */
const SHORT = 5000;

// The hub's order: by time, and lines of the same time as they were stored. Times have
// the same length and zone, so they compare as text.
const idOf = (line: Line) => Number(line.cursor.slice(line.cursor.indexOf(".") + 1));
export const compare = (a: Line, b: Line) =>
  a.time < b.time ? -1 : a.time > b.time ? 1 : idOf(a) - idOf(b);

/** Where a line belongs in lines that are in order. */
function placeOf(lines: Line[], line: Line): number {
  let low = 0;
  let high = lines.length;
  while (low < high) {
    const middle = (low + high) >> 1;
    if (compare(lines[middle]!, line) < 0) low = middle + 1;
    else high = middle;
  }
  return low;
}

/** Whether the line is there already. No two lines have the same cursor. */
export const has = (lines: Line[], line: Line) =>
  lines[placeOf(lines, line)]?.cursor === line.cursor;

/** Puts lines in their places, those that are there already only once. */
export function addLines(lines: Line[], added: Line[]): Line[] {
  const all = [...lines];
  for (const line of added) {
    // Nearly always the last place.
    if (all.length === 0 || compare(all.at(-1)!, line) < 0) all.push(line);
    else if (!has(all, line)) all.splice(placeOf(all, line), 0, line);
  }
  return all;
}

/**
 * Listens to a container's new lines until `signal` is aborted, also after the
 * connection was cut. Trying again, the banner and the login are `connection`'s part,
 * as for any request.
 */
export async function follow(options: {
  container: Container;
  connection: Connection;
  /** Where to go on from: all that the page has heard. Asked again for each try. */
  after: () => string;
  hear: (news: News) => void;
  onConnected: (connected: boolean) => void;
  signal: AbortSignal;
}): Promise<void> {
  const { connection, signal } = options;
  let short = false;
  try {
    while (!signal.aborted) {
      const stream = await connection.run(async () => {
        if (short) {
          // Otherwise something that cuts every stream would be asked without a pause.
          short = false;
          throw await whyCut(signal);
        }
        return openLive(options.container, options.after(), options.hear, signal);
      }, signal);
      if (signal.aborted) return;
      options.onConnected(true);
      const since = Date.now();
      const release = connection.streaming();
      try {
        await stream.cut;
      } finally {
        release();
      }
      if (signal.aborted) return;
      options.onConnected(false);
      short = Date.now() - since < SHORT;
    }
  } catch (error) {
    if (!signal.aborted) throw error;
  }
}
