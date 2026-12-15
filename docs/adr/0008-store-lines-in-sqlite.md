# 0008. Store log lines in one SQLite file through the pure-Go modernc.org/sqlite driver

- Status: accepted
- Date: 2026-12-15

## Context
Phase 4 in docs/PLAN.md makes the hub keep every line it receives and answer "the last N lines of container X since time T", also after a restart. docs/PLAN.md left storage open, "decided by the questions I'll ask of the data". Those questions are known now: lines of one container, optionally on one host, since a time, newest N, in time order; soon (Phase 5) filters for a web page; deleting by age (Phase 10); maybe full-text search later. ADR 0018 fixed what storage must hold: host and container name as labels, indexed with time, and container ID, image, compose project and compose service as unindexed attributes. A line's text is bytes and not guaranteed to be UTF-8 (ADR 0007). There is one hub process, a few agents and modest volume (one VPS). CI must build and test with no extra system packages, so the store cannot need a C compiler or a system library. `hub query` has to read while the hub writes. Issue #8 is where the code needs the choice.

## Decision
The hub stores lines in one SQLite database file at the path given by `-db` (default `logs.db`), opened through `database/sql` with the pure-Go driver `modernc.org/sqlite` (no cgo), in WAL journal mode. Lines go in table `lines` (`id`, `host`, `container`, `ts` as Unix nanoseconds, `stream`, `text` as a BLOB, `container_id`, `image`, `compose_project`, `compose_service`), with one index on `(container, host, ts, id)`. The schema version is kept in `PRAGMA user_version`, the file is created with mode 0600, and only `internal/store` imports the driver.

## Alternatives considered
- **`github.com/mattn/go-sqlite3`:** the most used SQLite driver, but it needs cgo and a C compiler, which goes against building with no extra system packages and breaks `CGO_ENABLED=0` and cross-compiled release builds.
- **`github.com/ncruces/go-sqlite3`:** also pure Go (SQLite compiled to WebAssembly, run by wazero). Viable, but it has a smaller user base, and `database/sql` is not its main API.
- **BadgerDB:** pure Go and fast at writes, but a key-value store: every filter the UI needs becomes a key layout or a secondary index we write and keep consistent ourselves, deleting by age needs value-log garbage collection, and there is no path to full-text search.
- **Append-only files of our own (one per container or per day):** no dependency, but we would own indexing, crash recovery, concurrent reads and deletion.
- **A database server (PostgreSQL, ClickHouse, Loki):** a second process to run and secure, against the project's aim of staying light.
- **The index as `(host, container, ts)`, in ADR 0018's order:** serves queries that name a host just as well, but a query by container name alone, which is every query on one VPS, could not use it.

## Consequences
- Easier: the UI's queries are SQL against one index; deleting old lines is one `DELETE ... WHERE ts < ?`; SQLite's FTS5 is a later path to full-text search; a backup is a copy of the file; `hub query` and the hub share the file.
- Harder: a large new dependency (the SQLite C library translated to Go, with its own `modernc.org/libc`), slower than cgo SQLite and much slower under the race detector; one writer at a time, so writes are bounded by a single connection; a query by container name alone across several hosts has to sort its matches instead of reading them in index order.
- We live with: the file, its `-wal` and `-shm` siblings and any copy of them hold every log line in plaintext, including secrets apps print by mistake; times are a 64-bit count of nanoseconds, so only times from 1678 to 2262 can be stored; with WAL and `synchronous=NORMAL` a power loss (not a process crash) can lose the last committed lines; two hub processes on one file are not supported; the hub no longer prints the lines it receives, so a hub running on the VPS it collects from does not feed its own output back to itself.

## Revisit when
- Inserts at the hub fall behind incoming lines on one real VPS, or the database file passes 10 GB.
- A second hub process needs to write the same store.
- A query the UI needs takes more than one second on a week of real logs.
