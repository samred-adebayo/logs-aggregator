import { LAST_MINUTE, type Range } from "./time";

// The only file that talks to the hub: a lint rule refuses `fetch` elsewhere.
// The replies are described in docs/ARCHITECTURE.md, under `internal/webapi`.

/** A container that has stored lines. `host` is "" when no host name is known. */
export interface Container {
  host: string;
  container: string;
}

export interface Line {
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
}

const PAGE_SIZE = 500;

/** How long a request may take, from asking to the last byte of the answer. */
const TIME_LIMIT = 15_000;

/** The hub gave no answer, so the same request may well succeed later. */
export class NoAnswerError extends Error {}

/**
 * Makes one request and reads its answer with `read`. A request that takes too long got
 * no answer. One that `signal` cancelled is neither: it ends with the signal's reason.
 */
async function ask<T>(
  path: string,
  read: (response: Response) => Promise<T>,
  signal?: AbortSignal,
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
    const response = await fetch(path, { signal: request.signal });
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

/** Reads an answer's JSON, or fails with a message that can be shown. */
async function readJson<T>(response: Response): Promise<T> {
  if (!response.ok) {
    const body = (await response.json().catch(() => null)) as { error?: string } | null;
    throw new Error(body?.error ?? `The hub answered with status ${response.status}.`);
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

/** Reads one API path. Every failure is an Error whose message can be shown. */
function get<T>(
  path: `/api/${string}`,
  query: Record<string, string>,
  signal?: AbortSignal,
): Promise<T> {
  const search = new URLSearchParams(query).toString();
  return ask<T>(search ? `${path}?${search}` : path, readJson, signal);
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
