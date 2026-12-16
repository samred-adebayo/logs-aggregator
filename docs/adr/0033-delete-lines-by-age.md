# 0033. Delete stored lines by age, in small batches, and reuse the space

- Status: accepted
- Date: 2026-12-16

## Context
The hub's store (ADR 0008) keeps every line for ever. The hub runs on the VPS whose apps it watches (ADR 0017), so the store competes with those apps for disk and needs a limit. docs/PLAN.md left open whether that limit is by age, by size, or both.

Three things shape the answer. The store has one connection and one writer at a time, so a long delete would hold up incoming lines, and with one stream per agent that holds up every container. The only index is `(container, host, ts, id)`, which cannot serve a delete by time alone. SQLite does not return freed space to the disk by itself: it keeps the freed pages in the file and reuses them.

## Decision
The hub deletes lines by age only. `hub -retention <age>` takes days (`30d`) or a Go duration (`36h`). The default is 30 days, and `0` switches deletion off.

- **What is old:** a line is deleted when its Docker timestamp is earlier than now minus the age.
- **When:** once when the hub starts, then every hour.
- **How:** for each (container, host) pair in the store, the hub deletes the old lines through the existing index, at most 1,000 per transaction, and lets waiting inserts in between transactions. The schema does not change.
- **Space:** freed pages stay in the file and are reused by new lines. The file levels off near the most it has held at once. It does not shrink.
- **Output:** at most one message per clean-up, so the hub's own logs do not grow with the lines it deletes (ADR 0017).

## Alternatives considered
- **By size only:** caps the disk directly, but how far back the logs go then depends on the noisiest container, and one app in a crash loop could push out every other app's history.
- **By age and by size:** the safest for the disk, but it needs a rule for whose lines go first when the size is reached. It can be added later without undoing this decision.
- **Off unless the flag is given:** an upgrade would never delete anything by surprise, but the store would keep growing for everyone who does not set it.
- **A new index on `ts`, and one delete by time:** simpler SQL, but the index takes disk for every line, slows every insert, needs a schema upgrade that blocks the hub's first start on a large file, and gives SQLite a second index it might pick for the existing queries.
- **One `DELETE` for everything old:** the least code, but it holds the only connection until it ends, so incoming lines wait.
- **`VACUUM` after each clean-up:** gives the space back, but rewrites the whole file, blocks writes while it runs, and needs free disk for a second copy.
- **SQLite's `auto_vacuum`:** can give space back gradually, but an existing file needs a full `VACUUM` to switch it on, and returning space that the next day's lines will need again gains little.
- **One file per day, deleting whole files:** gives space back at once, but every query would have to read and merge several files, against ADR 0008's single file.

## Consequences
- Easier: how far back the logs go is one setting that is easy to explain. The store has a limit without anyone setting one. Existing store files work unchanged. Lines keep arriving during a clean-up.
- Harder: a clean-up is many small statements instead of one. Changing the age means restarting the hub with a different flag.
- We live with: the first start after upgrading deletes lines older than 30 days unless the flag says otherwise. An app that logs heavily can still fill the disk within the age. A line can outlive its age by up to about an hour, or longer while the hub is stopped. A file that grew large stays large until someone runs `VACUUM` with the hub stopped. Deleted text can remain readable in the file's free pages until new lines overwrite it. Lines with a timestamp in the future stay until that time plus the age has passed.

## Revisit when
- The store uses more than a fifth of the VPS's disk with retention on.
- One container needs a different age from the others.
- A clean-up takes more than a minute in normal running, or agents visibly fall behind during one.
