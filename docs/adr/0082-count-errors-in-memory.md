# 0082. Count error lines per hour in memory, and filter by them while reading

- Status: accepted
- Date: 2026-12-24

## Context
The page is to mark containers that logged errors, and to show only a container's error lines. `logline.IsError` says from a line's text whether it is one. The store does not keep that answer, and its one index does not hold the text (ADR 0008), so counting errors means reading lines.

Reading and judging 1,000,000 lines takes about a second on a fast laptop and longer on a small server. The page will ask again every minute or less, for every container. The store has one connection, so long reads hold up incoming lines. Lines arrive late (ADR 0035) and are deleted by age and by size (ADR 0033, ADR 0043). The hub must stay small in memory. This builds on ADR 0030, ADR 0049 and ADR 0077 and replaces none of them.

## Decision
The hub counts error lines per container and hour in memory, and judges lines while reading when only errors are asked for. The store's format does not change.

- **Records:** one per container and host, with a fixed size of 26 hourly counts: the current hour, the 24 before it, and one ahead for clocks that differ. A stored line updates its record. At start, and for new containers each minute, a background task fills records from the store in short steps.
- **Counting since a time:** whole hours come from the record. The lines it does not cover are read from the store: part of an hour, or anything older than the record.
- **Deleting:** hours that lost lines leave the record, and what is left of them is read from the store.
- **`GET /api/containers?errors_since=<time>`** adds `errors` to each container. A request reads for about half a second at most. A container it could not finish has `null`, which means "not known yet".
- **`GET /api/lines?errors=only`** returns only error lines, with every other filter and in both orders. It reads in the steps of ADR 0077, so a page also ends after 2 seconds, and only `next` says whether there may be more.
- **Every line** in `/api/lines` and `/api/live` has `error`, true or false.
- **News of errors:** the page asks for the counts again. There is no stream for all containers.

## Alternatives considered
- **Store the answer with each line, with an index on error lines:** the fastest filter, and nothing to fill at start. But it changes the store's format, an older hub could no longer open the file, every existing line must be judged once during an upgrade, and a later change of the rule means judging them all again.
- **Read the lines at each request, with no records:** the least code. But a busy day takes a second or more each time, for every open page, on the connection that storing needs.
- **Remember only the last answer:** one number per container. But the page asks since a time that moves, so the oldest errors must be taken off again, which means reading them again.
- **Keep the time of each error in memory:** exact with no partial hour to read, but an app that logs only errors would fill the memory.
- **A live stream of errors from all containers:** news within a second, but it needs its own queue and its own way to catch up, for a mark that may be a minute late.
- **Refuse times older than a day:** no `null` for old times, but the page could then not ask what happened since yesterday morning.

## Consequences
- Easier: the counts are right after a restart, after late lines and after deletions, with no new dependency and nothing extra on disk. A record takes a few hundred bytes.
- Harder: storing, deleting and filling must keep the records right together, under one lock. A client must handle `null`, and must go on while `next` is not null.
- We live with: each start of the hub reads the last day of lines once, and counts can be `null` until that is done. A time more than a day ago is read from the store at each request. An hour with very many lines can take too long to read in part. A change of the rule changes the counts of old lines too, at the next start.

## Revisit when
- Counts stay `null` for more than a minute after a normal start of the hub.
- The page wants counts over a week, and asks for them often.
- Finding a container's errors usually takes several pages. Then storing the answer with each line is the next step.
