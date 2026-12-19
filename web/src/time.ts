// The API's times are UTC with 9 fractional digits. The page shows local time.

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
