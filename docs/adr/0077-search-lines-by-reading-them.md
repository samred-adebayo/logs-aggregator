# 0077. Search stored lines by reading them, with a `text` parameter on `GET /api/lines`

- Status: accepted
- Date: 2026-12-24

## Context
Finding a line today means reading each container's lines, because `GET /api/lines` needs a container and cannot filter by text (ADR 0030, ADR 0049). The store has no text index (ADR 0018), and ADR 0008 names SQLite's FTS5 as a later path, for when a query the UI needs takes more than one second on a week of real logs.

The store has one connection, so a query that reads for seconds would hold up incoming lines for as long. The hub runs beside the apps it watches (ADR 0017), so it must stay small in memory. A word that occurs nowhere makes a search read everything in its range. This builds on ADR 0030 and ADR 0049 and replaces neither.

## Decision
`GET /api/lines` takes an optional `text`. With it, the hub reads the lines in the time range, newest first, and returns those that contain the text.

- **Matching:** the text is a plain string, compared byte by byte, ignoring case for the letters A to Z only. No character is a wildcard.
- **Where:** `container` becomes optional when `text` is given. Without it, every container is searched, on every host or on the one that `host` names.
- **Order:** always newest first. `order=oldest` together with `text` is a 400.
- **Reading:** through the existing index, one container on one host at a time, in steps of at most 1,000 lines or 256 KiB of text (the line that reaches the size is the last). Nothing of the store is held between steps, so lines are stored in between. The hub always reads on in the container whose unread lines are the newest, so the results come out in order.
- **End of a page:** at `limit` lines, at 4 MiB of text, or after 2 seconds, whichever comes first. A page that ends on time may hold few lines or none.
- **Going on:** `next` keeps its `<ts>.<id>` form. It is the last line returned, or the place up to which everything was searched. It is null only when the whole range has been searched. The number of lines on a page says nothing about whether there are more.

## Alternatives considered
- **A full-text index (FTS5) now:** fast for whole words, but it takes disk for every line, slows every insert, changes the store's format, and finds words rather than any part of a line unless it uses an even larger trigram index. ADR 0008 asks for a measurement first, and this decision gives one.
- **`LIKE` in SQL:** less code of our own, but `%` and `_` must be escaped, it treats the bytes as text and so can stop at a zero byte, and a query that finds nothing reads the whole range in one go while it holds the only connection.
- **One SQL query that merges all containers:** SQLite would do the ordering, but the statement grows with the number of containers, up to a fixed limit of SQLite's, and it still needs a bound on what it reads.
- **A second connection for searches:** storing would not wait even for a step, but it adds a page cache in memory, and long reads keep the `-wal` file from being cleared.
- **A separate path such as `/api/search`:** the filters, limits, errors and cursor would be handled twice, as ADR 0049 already found for the order.
- **A limit on lines read instead of on time:** the same on every machine, but no one number suits both a fast laptop and a small, busy VPS.

## Consequences
- Easier: a line can be found without knowing its container. No change to the store's format, no new dependency, and nothing extra on disk or on each insert.
- Harder: a client must go on while `next` is not null, even after an empty page. The store has a third way of paging, whose statements `TestQueryPlans` must check too.
- We live with: a rare word in a long range takes several pages and keeps the hub's processor busy meanwhile. How far one page gets depends on the machine. Letters outside A to Z match only in the same case. Each page reads up to one step per container again.

## Revisit when
- A search across all containers over the range the page offers by default takes more than one second on a week of real logs. Then an FTS5 index is the next step.
- Agents' lines are visibly delayed while someone is searching.
- Someone needs to search for several words, or for a pattern.
