# 0043. Limit the store by size too, deleting the lines stored first

- Status: accepted
- Date: 2026-12-18

## Context
ADR 0033 deletes lines by age only. Its consequences name the gap: an app that logs heavily can still fill the disk within the age. The hub runs on the VPS whose apps it watches (ADR 0017), so a full disk stops the hub storing lines and can take down those apps. ADR 0033 turned down "by age and by size" only because it needs a rule for whose lines go first, and said it can be added later without undoing that decision. This ADR adds it. ADR 0033 still decides deletion by age, unchanged.

The same forces apply as in ADR 0033. The store has one connection, so a long delete holds up incoming lines. The only index is `(container, host, ts, id)`. SQLite keeps freed pages in the file and reuses them, so the file never shrinks by itself. Two more apply here. Only a whole page that is emptied goes back to SQLite's free list, so deleting lines spread across pages lowers the size in use only slowly. And counting the lines or bytes of one container walks every one of its index entries.

## Decision
`hub -max-size <size>` takes whole mebibytes or gibibytes (`512MiB`, `5GiB`). The default is `0`, which means no limit, and sizes under 64 MiB are refused.

- **What is measured:** the bytes of the store file that are in use, that is SQLite's page count minus its free pages, times the page size. Free pages do not count. The `-wal` file comes on top.
- **Whose lines go first:** the lines stored first, in the order the hub stored them, across every container and host. A line resent later with an old timestamp counts as stored late.
- **How:** the hub deletes the 1,000 lines stored first in one statement, reading the table in rowid order without an index. It measures again and repeats until the store is at or under the limit, or no lines are left. Each statement runs on its own, so inserts go in between. The schema does not change.
- **When:** at start, after the age clean-up, then every minute, and after each hourly age clean-up. One goroutine does both kinds, so they never overlap.
- **Output:** one message per check that deletes anything, `hub: deleted <n> lines to keep the store under <size>`, and nothing otherwise.

## Alternatives considered
- **The container with the most lines loses first:** this protects quiet apps' history from a noisy one. But finding that container counts every index entry of every container at each check, so the cost grows with the store. Its lines are spread across pages shared with other containers, so few pages are freed, the measured size falls slowly, and the hub deletes far more than it needs.
- **The oldest timestamp first, across the store:** this matches age deletion. But without an index on `ts`, which ADR 0033 turned down, each batch must merge the oldest lines of every container. Containers that log at the same moments make that many tiny batches.
- **A limit per container:** this is fair to each app, but it needs a setting per container, and new containers would need a default anyway.
- **Measure the file's size on disk:** this is simple, but the file never shrinks, so once it reached the limit every check would delete everything.
- **Trigger on free disk space:** this tracks the real danger, but it needs system calls that differ by platform, and depends on how much other apps write.
- **Check only on the hourly clean-up:** this is one schedule, but a crash-looping app could write an hour of lines past the limit.
- **Check on every insert:** this gives the tightest limit, but adds work to every batch on the one connection.
- **On by default:** this would protect everyone, but no default size fits every disk, and an upgrade would delete lines without warning.

## Consequences
- Easier: one setting caps the store's share of the disk, whatever the apps do. Each check costs three page counts when the store is under the limit. Existing files work unchanged, and lines keep arriving during a delete.
- Harder: how far back the logs go now depends on the noisiest app while the limit is reached. The hub has two schedules, hourly and every minute.
- We live with: the store can pass the limit by one minute of lines, and by at most 1,000 lines' worth of over-deletion below it. The file levels off near the limit plus one minute's growth, and a file that grew larger before stays large until `VACUUM`. A quiet container can lose every line to a noisy one. After an agent restart, its history is then read again from Docker (ADR 0046) and stored as new, so it goes last. Lines that arrive late with old timestamps outlive newer ones until their age runs out. The lines that go are the first stored, not exactly the oldest by time.

## Revisit when
- The size limit deletes lines on more than one check a day in normal running.
- After a size delete, the oldest line left is less than a day old.
- The store file grows more than 10% past `-max-size`.
- One app needs its history kept while another floods.
