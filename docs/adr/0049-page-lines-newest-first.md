# 0049. Page a container's lines newest first with an `order` parameter on `GET /api/lines`

- Status: accepted
- Date: 2026-12-18

## Context
ADR 0030 made `GET /api/lines` return one container's lines oldest first, a page at a time, with an opaque `next` cursor and no page numbers or offsets. When an app misbehaves the owner wants its latest lines first, and today a client must page through the whole range to reach them. That is slow on a phone. The hub's page (#31) needs to show the newest lines and then go back in time. Lines can also arrive late with old times, because agents resend unconfirmed lines (ADR 0035), so paging back must stay correct while lines are being stored. This builds on ADR 0030 and replaces none of it.

## Decision
`GET /api/lines` takes an optional `order` parameter: `oldest` (the default, unchanged behaviour) or `newest`. Any other value is a 400. With `order=newest`, lines come in descending (time, stored order), and `next` is the position of the last (oldest) line on the page. The next page holds the lines just before it. The cursor keeps its `<ts>.<id>` form and is sent back with the other parameters unchanged, `order` included. The store reads each page by walking its existing `(container, host, ts, id)` index backwards.

## Alternatives considered
- **A separate path such as `/api/lines/latest`:** the same filters, limits, errors and cursor would be handled twice, and the API would have two ways to say the same range.
- **A `before=` cursor next to `cursor=`:** it encodes the direction in which parameter carries the cursor, but the first page still needs a way to ask for "from the end", so a direction parameter is needed anyway.
- **The direction inside the opaque cursor:** a client could not ask for the first newest page without a cursor, and the cursor form documented in `docs/ARCHITECTURE.md` would change.
- **`order=asc|desc`:** shorter, but `newest`/`oldest` say what the client gets without knowing which field is sorted.
- **Counting the lines and jumping to the last page with an offset:** ADR 0030 rejected offsets, because lines arriving during paging shift the pages, and the count reads the whole range.
- **A new descending index:** SQLite already walks an ascending index backwards without sorting, so a second index would only cost disk and write time.

## Consequences
- Easier: the page can show the latest lines of a container at once, and page back without loading the range. `curl` can do the same. No schema change and no new dependency.
- Harder: the store has two paging methods, `Between` and `BetweenNewest`, with their own statements. They must be kept in step and both checked by `TestQueryPlans`.
- We live with: a newest-first run does not return lines stored after its first page that sort after its cursor, including a line stored later with the cursor's exact time. A client sees them by starting again from the first page, or with live tail (#32). With an empty host, each page still reads up to `limit` lines per host and merges them in memory, as `Between` does.

## Revisit when
- A container is followed on more than 20 hosts, so merging per-host reads makes one page noticeably slow.
- The page needs to page forward and backward from the same point (for example around a search hit), which would call for a cursor that carries its direction.
