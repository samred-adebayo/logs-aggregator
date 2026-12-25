import { isExposed } from "./address";
import { LAST_MINUTE, type Range } from "./time";

// The only file that talks to the hub: a lint rule refuses `fetch` elsewhere.
// The replies are described in docs/ARCHITECTURE.md, under `internal/webapi`.

/** A container that has stored lines. `host` is "" when no host name is known. */
export interface Container {
  host: string;
  container: string;
}

export interface Line {
  /** Its place among the container's lines, `<time>.<id>`. No two lines share one. */
  cursor: string;
  /** UTC with nanoseconds. Keep it a string: a number would round it. */
  time: string;
  host: string;
  container: string;
  stream: "stdout" | "stderr";
  /** Whether the line reports an error, as the hub judges its text. */
  error: boolean;
  text: string;
  /** The exact bytes, only when the text is not valid UTF-8. */
  text_base64?: string;
  container_id: string;
  image: string;
  compose_project: string;
  compose_service: string;
}

export interface Page {
  /** Newest first, as the hub sends them. */
  lines: Line[];
  /** Where the next older page starts, or null when there is none. */
  next: string | null;
  /** Every line that the hub stored up to here was there to be read. */
  position: string;
}

const PAGE_SIZE = 500;

/** How long the hub may say nothing before the answer, or in the middle of it. */
const TIME_LIMIT = 15_000;

/**
 * How long a whole request may take, however steadily its answer arrives. It leaves a
 * slow connection time for a page of very long lines. The live stream has no such limit.
 */
const TOTAL_LIMIT = 300_000;

/**
 * The hub gave no answer, or a proxy in front of it said so. The same request may well
 * succeed later.
 */
export class NoAnswerError extends Error {}

/**
 * Nothing at all was heard in time. The hub may be gone, or the request may still wait
 * for one of the browser's few connections.
 */
export class SilentError extends NoAnswerError {}

/** The hub wants a login first, or the one this browser had has ended. */
export class LoggedOutError extends Error {}

export class WrongPasswordError extends Error {}

/** After too many wrong passwords the hub looks at none for a while. */
export class TooManyTriesError extends Error {
  constructor(readonly seconds: number) {
    super("Too many wrong tries.");
  }
}

/**
 * Makes one request and reads its answer with `read`. A request that hears nothing for
 * too long, or is not complete within the total limit, got no answer. One that `signal`
 * cancelled is neither: it ends with the signal's reason.
 */
async function ask<T>(
  path: string,
  read: (response: Response) => Promise<T>,
  signal?: AbortSignal,
  init?: RequestInit,
): Promise<T> {
  const request = new AbortController();
  const cancel = () => request.abort(signal!.reason);
  if (signal?.aborted) cancel();
  signal?.addEventListener("abort", cancel);
  let late = false;
  const giveUp = () => {
    late = true;
    request.abort();
  };
  const total = setTimeout(giveUp, TOTAL_LIMIT);
  let limit: ReturnType<typeof setTimeout>;
  const wait = () => {
    clearTimeout(limit);
    limit = setTimeout(giveUp, TIME_LIMIT);
  };
  wait();
  let answered = false;
  try {
    const response = await fetch(path, { ...init, signal: request.signal });
    answered = true;
    wait();
    return await read(watched(response, wait));
  } catch (cause) {
    if (signal?.aborted) throw signal.reason;
    if (late) {
      const Kind = answered ? NoAnswerError : SilentError;
      throw new Kind("The hub took too long to answer.", { cause });
    }
    if (!answered) throw new NoAnswerError("The hub could not be reached.", { cause });
    throw cause;
  } finally {
    clearTimeout(limit!);
    clearTimeout(total);
    signal?.removeEventListener("abort", cancel);
  }
}

/** The same answer, which calls `onPiece` for every piece of it that arrives. */
function watched(response: Response, onPiece: () => void): Response {
  if (!response.body) return response;
  const pieces = new TransformStream<Uint8Array<ArrayBuffer>, Uint8Array<ArrayBuffer>>({
    transform(piece, out) {
      onPiece();
      out.enqueue(piece);
    },
  });
  return new Response(response.body.pipeThrough(pieces), response);
}

/**
 * Whether a proxy or tunnel answers with this status when it cannot reach the hub. 520 to
 * 530 are Cloudflare's own.
 */
const isGatewayStatus = (status: number) =>
  (status >= 502 && status <= 504) || (status >= 520 && status <= 530);

/** Reads an answer's JSON, or fails with a message that can be shown. */
async function readJson<T>(response: Response): Promise<T> {
  if (!response.ok) {
    const body = (await response.json().catch(() => null)) as { error?: unknown } | null;
    // Every error of the hub's own has this text, whatever its status.
    if (typeof body?.error === "string") throw new Error(body.error);
    if (isGatewayStatus(response.status)) {
      throw new NoAnswerError("The hub could not be reached.");
    }
    throw new Error(`The hub answered with status ${response.status}.`);
  }
  try {
    return (await response.json()) as T;
  } catch (cause) {
    // Anything but a syntax error means that the connection broke halfway.
    if (!(cause instanceof SyntaxError)) {
      throw new NoAnswerError("The hub's answer broke off.", { cause });
    }
    throw new Error("The hub's answer could not be read.", { cause });
  }
}

/**
 * Reads one API path. A LoggedOutError is for `connection.ts`; every other failure is an
 * Error whose message can be shown.
 */
function get<T>(
  path: `/api/${string}`,
  query: Record<string, string>,
  signal?: AbortSignal,
): Promise<T> {
  const search = new URLSearchParams(query).toString();
  return ask<T>(
    search ? `${path}?${search}` : path,
    (response) => {
      if (response.status === 401) throw new LoggedOutError("Log in first.");
      return readJson<T>(response);
    },
    signal,
  );
}

export interface Session {
  /** Whether the hub has a password. Without one there is no login at all. */
  password: boolean;
  logged_in: boolean;
  /**
   * The browser still has a login that no longer counts: it ran out, or the hub was
   * restarted. After logging out it has none.
   */
  expired: boolean;
}

/** Asks whether this browser is logged in. The hub answers this without a login. */
export function getSession(signal?: AbortSignal): Promise<Session> {
  return get<Session>("/api/session", {}, signal);
}

/**
 * Logs this browser in. The hub answers with a cookie that no script can read, this one
 * included; the browser sends it along by itself from then on.
 */
export async function logIn(password: string, signal?: AbortSignal): Promise<void> {
  // The form can't be used then either. This is the last place before it leaves.
  if (isExposed(location)) throw new Error("Open this page over HTTPS to log in.");
  await ask(
    "/api/login",
    (response) => {
      if (response.status === 401) throw new WrongPasswordError("Wrong password.");
      if (response.status === 429) {
        throw new TooManyTriesError(Number(response.headers.get("Retry-After")) || 1);
      }
      return readJson(response);
    },
    signal,
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ password }),
    },
  );
  // Over plain HTTP from another machine the browser throws the cookie away, and the
  // login would only come back, without a word.
  if (!(await getSession(signal)).logged_in) {
    throw new Error(
      "The password is right, but the browser did not keep the login. Open this page over HTTPS.",
    );
  }
}

/** Ends this browser's login, in the hub too. */
export async function logOut(signal?: AbortSignal): Promise<void> {
  await ask("/api/logout", readJson, signal, { method: "POST" });
}

/** Lists every container that has stored lines. */
export async function getContainers(signal?: AbortSignal): Promise<Container[]> {
  const body = await get<{ containers: Container[] }>("/api/containers", {}, signal);
  return body.containers;
}

/** A container with its error lines since a time. `null` is "not known yet". */
export type ErrorCount = Container & { errors: number | null };

/** Counts every container's error lines since `since`, in milliseconds. */
export async function getErrorCounts(
  since: number,
  signal?: AbortSignal,
): Promise<ErrorCount[]> {
  const body = await get<{ containers: ErrorCount[] }>(
    "/api/containers",
    { errors_since: new Date(since).toISOString() },
    signal,
  );
  return body.containers;
}

/**
 * Reads a container's newest lines in a range, or the page before them when `cursor`
 * is the `next` of the page after. With no host the hub answers for every host: its API
 * cannot ask for lines that have no host name.
 */
export function getNewestLines(
  of: Container,
  range: Range,
  cursor: string | null,
  signal?: AbortSignal,
): Promise<Page> {
  return get<Page>(
    "/api/lines",
    {
      ...containerQuery(of),
      ...boundsQuery(range),
      order: "newest",
      limit: String(PAGE_SIZE),
      ...(cursor === null ? {} : { cursor }),
    },
    signal,
  );
}

const containerQuery = (of: Container): Record<string, string> => ({
  ...(of.host ? { host: of.host } : {}),
  container: of.container,
});

const boundsQuery = (range: Range): Record<string, string> => ({
  ...(range.start === undefined ? {} : { start: new Date(range.start).toISOString() }),
  // The hub takes years of four digits. No line is later than the last of them.
  ...(range.end === undefined || range.end > LAST_MINUTE
    ? {}
    : { end: new Date(range.end).toISOString() }),
  ...(range.onlyErrors ? { errors: "only" } : {}),
});

/** A search reads for a while at the hub, so its pages are smaller. */
const SEARCH_SIZE = 100;

/**
 * Reads the newest lines with `text` in them, in one container or, when `where` is null,
 * in all. A page can end before it is full, even empty: `next` is null only once the
 * whole range was searched.
 */
export function searchLines(
  text: string,
  where: Container | null,
  range: Range,
  cursor: string | null,
  signal?: AbortSignal,
): Promise<Page> {
  return get<Page>(
    "/api/lines",
    {
      text,
      ...(where ? containerQuery(where) : {}),
      ...boundsQuery(range),
      order: "newest",
      limit: String(SEARCH_SIZE),
      ...(cursor === null ? {} : { cursor }),
    },
    signal,
  );
}

/**
 * Reads the lines after a cursor. They come oldest first, and `next` is where the page
 * after starts, or null when there is none.
 */
export function getNewerLines(
  of: Container,
  cursor: string,
  signal?: AbortSignal,
  limit = PAGE_SIZE,
): Promise<Page> {
  return get<Page>(
    "/api/lines",
    { ...containerQuery(of), order: "oldest", limit: String(limit), cursor },
    signal,
  );
}

/** How many lines are read on each side of the line that the list opens at. */
const AROUND = 250;

export interface Around extends Page {
  /** Where the next newer page starts, or null when there is none. */
  newer: string | null;
  /** The line at the place asked for, or the nearest one when it is gone. */
  near: Line | undefined;
}

/** Reads the line whose cursor is `at`, and the lines before and after it. */
export async function getLinesAround(
  of: Container,
  at: string,
  signal?: AbortSignal,
): Promise<Around> {
  // The cursor just past the line: what is older than that starts with the line itself.
  const [time, id] = at.split(".");
  const [older, newer] = await Promise.all([
    get<Page>(
      "/api/lines",
      {
        ...containerQuery(of),
        order: "newest",
        limit: String(AROUND),
        cursor: `${time}.${BigInt(id!) + 1n}`,
      },
      signal,
    ),
    getNewerLines(of, at, signal, AROUND),
  ]);
  return {
    lines: [...newer.lines.toReversed(), ...older.lines],
    next: older.next,
    newer: newer.next,
    position: older.position,
    near: older.lines[0] ?? newer.lines[0],
  };
}

/** What a live stream says. Each kind says up to which position the page now knows all. */
export type News =
  /** New lines in the order they were stored, or none, as a sign of life. */
  | { kind: "lines"; lines: Line[]; position: string }
  /** The hub can't say what the page missed, so it has to load its lines again. */
  | { kind: "reset"; reason: "restart" | "missed"; position: string };

/**
 * The hub says something every 15 seconds. When not one byte of a ready stream came for
 * this long, the connection is dead.
 */
const SILENCE = 40_000;

/**
 * Opens the stream of a container's new lines, after those up to `after`. It reads the
 * stream itself, because `EventSource` tells of an event only once all of it is there: a
 * long line on a slow connection would look like a dead one. The stream is there
 * once the hub has really answered; `cut` then says when it ended, for whatever reason.
 * Without an answer it fails like any other request.
 */
export async function openLive(
  of: Container,
  after: string,
  hear: (news: News) => void,
  signal: AbortSignal,
): Promise<{ cut: Promise<void> }> {
  signal.throwIfAborted();
  const query = new URLSearchParams({
    ...(of.host ? { host: of.host } : {}),
    container: of.container,
    after,
  });
  const request = new AbortController();
  let heard = Date.now();
  let limit = TIME_LIMIT;
  let isReady: (yes: boolean) => void;
  const ready = new Promise<boolean>((done) => (isReady = done));

  const tell = (name: string, data: string) => {
    if (name === "ready") {
      limit = SILENCE;
      heard = Date.now();
      isReady(true);
    } else if (name === "lines") {
      hear({
        kind: "lines",
        ...(JSON.parse(data) as { lines: Line[]; position: string }),
      });
    } else if (name === "beat") {
      hear({ kind: "lines", lines: [], ...(JSON.parse(data) as { position: string }) });
    } else if (name === "reset") {
      hear({
        kind: "reset",
        ...(JSON.parse(data) as { reason: "restart" | "missed"; position: string }),
      });
    }
  };
  const read = async () => {
    const close = () => request.abort();
    signal.addEventListener("abort", close);
    // By the time of day: a phone that was asleep must notice at once.
    const watch = setInterval(() => {
      if (Date.now() - heard >= limit) close();
    }, 1000);
    try {
      const response = await fetch(`/api/live?${query.toString()}`, {
        headers: { Accept: "text/event-stream" },
        signal: request.signal,
      }).catch(() => null);
      if (!response?.ok || !response.body) return;
      const body = response.body.getReader();
      const take = eventReader((name, data) => {
        if (request.signal.aborted) return;
        try {
          tell(name, data);
        } catch (error) {
          // A mistake in the page must not end the stream, or the line comes for ever.
          reportError(error);
        }
      });
      for (;;) {
        const piece = await body.read().catch(() => null);
        if (!piece || piece.done || request.signal.aborted) return;
        // Before "ready", only that event ends the wait. After it, every byte counts as
        // life, because one long line can take minutes to arrive.
        if (limit === SILENCE) heard = Date.now();
        take(piece.value);
      }
    } finally {
      close();
      clearInterval(watch);
      signal.removeEventListener("abort", close);
    }
  };
  const cut = read();

  if (!(await Promise.race([ready, cut.then(() => false)]))) {
    signal.throwIfAborted();
    throw await whyCut(signal);
  }
  return { cut };
}

/**
 * Puts the hub's events together from the pieces they arrive in, and tells each one once
 * it is complete. It knows only what the hub sends: a name, then one line of data.
 */
function eventReader(tell: (name: string, data: string) => void) {
  const decoder = new TextDecoder();
  let rest = "";
  let name = "";
  let data = "";
  return (piece: Uint8Array) => {
    // Only the new piece is searched, so a long line is not searched again and again.
    const lines = decoder.decode(piece, { stream: true }).split("\n");
    lines[0] = rest + lines[0]!;
    rest = lines.pop()!;
    for (const line of lines) {
      if (line.startsWith("event: ")) name = line.slice(7);
      else if (line.startsWith("data: ")) data = line.slice(6);
      else if (line === "") {
        tell(name, data);
        name = data = "";
      }
    }
  };
}

/** Why a stream failed. One that breaks does not tell, so this asks the hub. */
export async function whyCut(signal: AbortSignal): Promise<Error> {
  let session: Session;
  try {
    session = await getSession(signal);
  } catch (cause) {
    if (signal.aborted) throw cause;
    return cause instanceof NoAnswerError
      ? cause
      : new NoAnswerError("The live connection failed.", { cause });
  }
  if (!session.logged_in) return new LoggedOutError("Log in first.");
  // The hub is there, but something between it and the page cuts the stream.
  return new NoAnswerError("The live connection was cut.");
}
