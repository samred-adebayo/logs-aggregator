// The API's times are UTC with 9 fractional digits. The page shows local time.
import { createSignal, onCleanup } from "solid-js";

/** Cuts a time to milliseconds, all that a JavaScript Date can hold. */
function toDate(time: string): Date {
  return new Date(time.replace(/(\.\d{3})\d*Z$/, "$1Z"));
}

const pad = (n: number, width = 2) => String(n).padStart(width, "0");

/** The local time of day, such as 14:02:11.204. */
export function clockTime(time: string): string {
  const d = toDate(time);
  const clock = [d.getHours(), d.getMinutes(), d.getSeconds()].map((n) => pad(n));
  return `${clock.join(":")}.${pad(d.getMilliseconds(), 3)}`;
}

/** The local zone at that time, such as UTC+1 or UTC+5:30. */
export function zoneName(time: string): string {
  const ahead = -toDate(time).getTimezoneOffset();
  if (ahead === 0) return "UTC";
  const minutes = Math.abs(ahead);
  const rest = minutes % 60 ? `:${pad(minutes % 60)}` : "";
  return `UTC${ahead > 0 ? "+" : "-"}${Math.floor(minutes / 60)}${rest}`;
}

const DAYS = "Sunday Monday Tuesday Wednesday Thursday Friday Saturday".split(" ");
const MONTHS =
  "January February March April May June July August September October November December".split(
    " ",
  );

const localDay = (d: Date) =>
  `${pad(d.getFullYear(), 4)}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;

/** The local day of a line's time, or today's, such as 2026-12-18. */
export const dayOf = (time?: string) => localDay(time ? toDate(time) : new Date());

/**
 * Today's local day, looked at once a minute: a page left open past midnight must not
 * show yesterday's lines as today's.
 */
export function createToday() {
  const [today, setToday] = createSignal(dayOf());
  const clock = setInterval(() => setToday(dayOf()), 60_000);
  onCleanup(() => clearInterval(clock));
  return today;
}

/** The local day in words, such as Friday 18 December 2026. */
export function dayName(time: string): string {
  const d = toDate(time);
  return `${DAYS[d.getDay()]} ${d.getDate()} ${MONTHS[d.getMonth()]} ${d.getFullYear()}`;
}

/** The local day and time, such as 2026-12-18 14:02:11.204. */
export const localTime = (time: string) => `${dayOf(time)} ${clockTime(time)}`;

const MINUTE = 60_000;
/** How many minutes each preset looks back. */
const PRESETS = { "15m": 15, "1h": 60, "24h": 24 * 60 };
type Preset = keyof typeof PRESETS;

/**
 * Which lines to show. Either those with `start <= time < end`, in milliseconds since
 * 1970, both on a whole minute: a bound that is missing is open, so `latest` has
 * neither. The start of a preset is worked out once, when it is chosen, so older pages
 * keep it. Or, for `around`, those before and after the line at `at`, its cursor.
 * With `onlyErrors` only the error lines among them, which "around" never has.
 */
export interface Range {
  choice: "latest" | Preset | "custom" | "around";
  start?: number;
  end?: number;
  at?: string;
  onlyErrors?: true;
}

export const LATEST: Range = { choice: "latest" };

/**
 * The same range, with only the error lines or with all. Around a line all are shown, so
 * asking for errors there goes to the latest ones.
 */
export function withErrors(range: Range, on: boolean | undefined): Range {
  const { onlyErrors, ...all } = range;
  if (on) {
    return { ...(all.choice === "around" ? LATEST : all), onlyErrors: true };
  }
  if (!onlyErrors) return range;
  return all.choice === "latest" ? LATEST : all;
}

/** The range a choice means now. Custom begins as the last hour. */
export function rangeFor(choice: Exclude<Range["choice"], "around">): Range {
  const now = Math.floor(Date.now() / MINUTE) * MINUTE;
  if (choice === "latest") return LATEST;
  if (choice === "custom") return customRange(now - 60 * MINUTE, now);
  return { choice, start: now - PRESETS[choice] * MINUTE };
}

/** The range between two minutes. The minute of `to` is included. */
export const customRange = (from: number, to: number): Range => ({
  choice: "custom",
  start: from,
  end: to + MINUTE,
});

/** The last minute a range includes: what its "to" field shows. */
export const lastMinute = (range: Range) => range.end! - MINUTE;

/** Such as "Since 13:48", with the day when that is not `today`. */
export function sinceText(start: number, today: string): string {
  const d = new Date(start);
  const day = `${d.getDate()} ${MONTHS[d.getMonth()]!.slice(0, 3)}, `;
  const clock = `${pad(d.getHours())}:${pad(d.getMinutes())}`;
  return `Since ${localDay(d) === today ? "" : day}${clock}`;
}

/** Such as "Around 18 Dec, 14:02". */
export function aroundText(ms: number): string {
  const d = new Date(ms);
  const day = `${d.getDate()} ${MONTHS[d.getMonth()]!.slice(0, 3)}`;
  return `Around ${day}, ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

/** Such as "14:02 on 18 December". */
export function momentText(ms: number): string {
  const d = new Date(ms);
  const clock = `${pad(d.getHours())}:${pad(d.getMinutes())}`;
  return `${clock} on ${d.getDate()} ${MONTHS[d.getMonth()]}`;
}

/** A cursor as the API gives it, `<nanoseconds>.<id>`, with an id of at least 1. */
const CURSOR = /^\d+\.\d*[1-9]\d*$/;

/**
 * The time inside a cursor, in milliseconds. The digits below a millisecond are cut off
 * the text: as a number, the nanoseconds would be rounded.
 */
export const cursorTime = (cursor: string) =>
  Number(cursor.slice(0, cursor.indexOf(".")).slice(0, -6));

/** A time as a browser's date and time field holds it: local, such as 2026-12-18T14:04. */
export function toField(ms: number): string {
  const d = new Date(ms);
  return `${localDay(d)}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

/** The last minute, in UTC, of a year with four digits. */
export const LAST_MINUTE = Date.UTC(9999, 11, 31, 23, 59);

/** The time in such a field, or NaN when it is not filled in. */
export const fromField = (value: string) =>
  // West of Greenwich, the last hours that a field can hold are in the year 10000.
  Math.min(new Date(value).getTime(), LAST_MINUTE);

const toAddress = (ms: number) => new Date(ms).toISOString().slice(0, 16) + "Z";

function fromAddress(text: string | null): number {
  const ms = /^\d{4}-\d\d-\d\dT\d\d:\d\dZ$/.test(text ?? "") ? Date.parse(text!) : NaN;
  // A day such as 30 February must not become another day.
  return !Number.isNaN(ms) && toAddress(ms) === text ? ms : NaN;
}

/**
 * The part of the page's address that holds a range, and whether only the error lines
 * are asked for. Latest with all lines adds nothing.
 */
export function rangeQuery(range: Range): Record<string, string> {
  return {
    ...boundsOf(range),
    ...(range.onlyErrors ? { errors: "only" } : {}),
  };
}

function boundsOf(range: Range): Record<string, string> {
  if (range.choice === "latest") return {};
  if (range.choice === "around") return { range: "around", at: range.at! };
  if (range.choice !== "custom") return { range: range.choice };
  return {
    range: "custom",
    from: toAddress(range.start!),
    to: toAddress(lastMinute(range)),
  };
}

/** Reads what `rangeQuery` wrote. Anything else means Latest, with all lines. */
export function readRange(query: URLSearchParams): Range {
  const range = readBounds(query);
  if (query.get("errors") !== "only" || range.choice === "around") return range;
  return withErrors(range, true);
}

function readBounds(query: URLSearchParams): Range {
  const choice = query.get("range") ?? "";
  if (Object.hasOwn(PRESETS, choice)) return rangeFor(choice as Preset);
  if (choice === "around") {
    const at = query.get("at") ?? "";
    return CURSOR.test(at) ? { choice: "around", at } : LATEST;
  }
  if (choice !== "custom") return LATEST;
  const from = fromAddress(query.get("from"));
  const to = fromAddress(query.get("to"));
  return from <= to ? customRange(from, to) : LATEST;
}
