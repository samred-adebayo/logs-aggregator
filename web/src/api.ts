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

/** How long a request may take, from asking to the last byte of the answer. */
const TIME_LIMIT = 15_000;

/**
 * The hub gave no answer, or a proxy in front of it said so. The same request may well
 * succeed later.
 */
export class NoAnswerError extends Error {}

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
 * Makes one request and reads its answer with `read`. A request that takes too long got
 * no answer. One that `signal` cancelled is neither: it ends with the signal's reason.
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
  const limit = setTimeout(() => {
    late = true;
    request.abort();
  }, TIME_LIMIT);
  let answered = false;
  try {
    const response = await fetch(path, { ...init, signal: request.signal });
    answered = true;
    return await read(response);
  } catch (cause) {
    if (signal?.aborted) throw signal.reason;
    if (late) throw new NoAnswerError("The hub took too long to answer.", { cause });
    if (!answered) throw new NoAnswerError("The hub could not be reached.", { cause });
    throw cause;
  } finally {
    clearTimeout(limit);
    signal?.removeEventListener("abort", cancel);
  }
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
      ...(of.host ? { host: of.host } : {}),
      container: of.container,
      ...(range.start === undefined
        ? {}
        : { start: new Date(range.start).toISOString() }),
      // The hub takes years of four digits. No line is later than the last of them.
      ...(range.end === undefined || range.end > LAST_MINUTE
        ? {}
        : { end: new Date(range.end).toISOString() }),
      order: "newest",
      limit: String(PAGE_SIZE),
      ...(cursor === null ? {} : { cursor }),
    },
    signal,
  );
}

/** What a live stream says. Each kind says up to which position the page now knows all. */
export type News =
  /** New lines in the order they were stored, or none, as a sign of life. */
  | { kind: "lines"; lines: Line[]; position: string }
  /** The hub can't say what the page missed, so it has to load its lines again. */
  | { kind: "reset"; reason: "restart" | "missed"; position: string };

/** The hub says something every 15 seconds. After this long, the connection is dead. */
const SILENCE = 40_000;

/**
 * Opens the stream of a container's new lines, after those up to `after`. It is there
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
  const source = new EventSource(`/api/live?${query.toString()}`);
  let heard = Date.now();
  let limit = TIME_LIMIT;
  // It would try again by itself, at its own pace and without a word about why.
  const cut = new Promise<void>((done) => {
    const close = () => {
      source.close();
      clearInterval(watch);
      signal.removeEventListener("abort", close);
      done();
    };
    // By the time of day: a phone that was asleep must notice at once.
    const watch = setInterval(() => {
      if (Date.now() - heard >= limit) close();
    }, 1000);
    source.addEventListener("error", close);
    signal.addEventListener("abort", close);
  });
  const on = <T>(name: string, listen: (data: T) => void) =>
    source.addEventListener(name, (event: MessageEvent<string>) => {
      heard = Date.now();
      listen(JSON.parse(event.data) as T);
    });
  const ready = new Promise<boolean>((yes) => {
    on("ready", () => {
      limit = SILENCE;
      yes(true);
    });
  });
  on<{ lines: Line[]; position: string }>("lines", (data) =>
    hear({ kind: "lines", ...data }),
  );
  on<{ position: string }>("beat", (data) => hear({ kind: "lines", lines: [], ...data }));
  on<{ reason: "restart" | "missed"; position: string }>("reset", (data) =>
    hear({ kind: "reset", ...data }),
  );

  if (!(await Promise.race([ready, cut.then(() => false)]))) {
    signal.throwIfAborted();
    throw await whyCut(signal);
  }
  return { cut };
}

/** Why a stream failed. The browser does not tell, so this asks the hub. */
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
