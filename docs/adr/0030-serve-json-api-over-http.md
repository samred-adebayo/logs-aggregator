# 0030. Serve stored lines to the page as a JSON API over net/http, on a second loopback listener

- Status: accepted
- Date: 2026-12-16

## Context
The hub stores lines (ADR 0008) but has no web server, so only `hub query` can read them. The hub's web page will get all its data from the hub, so the hub needs an interface a browser can call. Three facts shape it. A line's text is bytes and not always valid UTF-8 (ADR 0007), while JSON strings must be valid Unicode. Times are nanoseconds, which a JavaScript number cannot hold exactly. And there is no login until Phase 8, while logs can hold secrets, so nothing but the hub's own page on the same machine may read them. ADR 0017 also forbids the hub from writing to its own output for each line.

## Decision
The hub serves a read-only JSON API with Go's standard `net/http` on its own listener, `-web`, default `127.0.0.1:7071`, next to the gRPC listener. A non-loopback `-web` is refused until the page has a login.

- `GET /api/containers` returns the (host, container) pairs that have lines. `GET /api/lines` returns one container's lines with start <= time < end, oldest first, a page at a time.
- Times are RFC 3339 strings in UTC with 9 fractional digits. The position of the next page is an opaque string, `next`, which is null when there is no further page.
- `text` is always a valid string, with each invalid byte replaced by U+FFFD. Only when the text is not valid UTF-8, `text_base64` is also present and holds the exact bytes.
- Errors are `{"error": "<message>"}` with a 4xx or 5xx status.
- The API sends no CORS headers, refuses requests a browser marks as coming from another origin, and refuses a `Host` that is not loopback.
- The paths carry no version, because the only supported client is the page that ships with the same hub.

## Alternatives considered
- **gRPC-Web or Connect from the browser:** one typed contract for everything, but it adds a dependency and generated browser code, and changes the agent's contract package for two simple reads.
- **A router or web framework (chi, gin, echo):** nothing here needs more than `http.ServeMux`.
- **HTTP and gRPC on one port:** one address to remember, but it needs a multiplexer, and the two have different futures: the page will be reached from outside behind a login, while the gRPC port is never published (ADR 0017).
- **Text always as base64:** exact and uniform, but unreadable with `curl`, larger, and every client must decode every line for the sake of rare ones.
- **Only the replaced text, without the bytes:** simpler, but the original bytes could not be recovered through the API.
- **Page numbers or offsets:** lines arriving during paging would shift the pages, and the store would reread everything it skips.

## Consequences
- Easier: the page, `curl` and tests read the same data. No new dependency. The web address can be opened up later without touching the agent's link.
- Harder: the hub runs two servers that must start and stop together. The JSON shape is hand-written, so it has to be kept in step with `docs/ARCHITECTURE.md`.
- We live with: any program or user on the same machine can read every stored line until the login exists. The `Host` check must be changed when the page is served under a real name. A client that wants exact text must look for `text_base64`. API reads and agent writes share the store's one connection, so a slow read delays writes.

## Revisit when
- The page's login is built and the web address may leave loopback.
- A program other than the hub's own page needs the API, so its paths need a version.
- Agents' lines are visibly delayed while someone is paging through logs.
