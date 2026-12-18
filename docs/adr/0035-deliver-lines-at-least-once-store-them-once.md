# 0035. Resend lines until the hub confirms them, and let the hub store a repeat once

- Status: accepted
- Date: 2026-12-17

## Context
Until now the agent exited as soon as it could not send, and the lines on their way were lost: ADR 0007 chose a stream without acknowledgements and left delivery to Phase 7. A restarted agent reads every container from the first line Docker still has, and the hub stored all of those lines again. On the VPS the agent restarts on every update (ADR 0017), so every update doubled the stored history.

Docker already keeps each container's output on disk, so most lines exist in a second place while the hub is away. Two real lines can have the same container, time, stream and text, so "looks the same" is not enough to call a line a repeat. ADR 0007 named the need for acknowledgements as a reason to look at the link again, and allowed for a second RPC. This decision adds one. The rest of ADR 0007 (gRPC, the shared contract, text as bytes) stands, and so does ADR 0036: every connection is checked as before.

## Decision
The agent sends each line until the hub confirms that it is stored, and the hub stores a repeated line once.

- **What is resent:** every line the hub has not confirmed. The agent sends on a new two-way call, `Hub.Deliver(stream Line) returns (stream Ack)`. An `Ack` says how many lines of this stream have been handled, and is sent only after the store has them. After a lost link the agent reconnects, waiting from 250 ms up to 15 s between tries, and sends the unconfirmed lines again in order. `Hub.Push` stays for older agents.
- **Where lines are kept:** in the agent's memory, up to 16 MiB for all containers together. Past that the agent stops reading from Docker, and later lines wait in Docker's own log files until the hub is back. The agent writes no lines to disk. After an agent restart it reads again everything Docker still has and resends it.
- **How a repeat is recognised:** a line is identified by host, container name, container ID, time, stream, text, and its occurrence. The occurrence is 1 for the first line with those values, 2 for the second, and so on, counted by the agent in the order of Docker's log, so it comes out the same on every read. The hub stores a line only if it holds fewer identical lines than its occurrence. Occurrence 0 means unknown, as from an older agent, and is stored without a check.
- **Lines that can never be stored:** a line over 4 MiB, or one the hub refuses for an invalid time or stream, is dropped with one message, so that it does not block every line behind it.
- **When the agent gives up:** only when trying again cannot help, because the hub does not accept its key or the hub's certificate is not the pinned one (ADR 0036). It then exits with an error, at the start or after any reconnect.

## Alternatives considered
- **Accept the loss, as before:** nothing to build, but the minutes around a failure are the ones the owner wants to read.
- **Resend, and keep the repeats:** simpler, but every agent update would store the whole history again.
- **Keep the unsent lines in a file on the agent's disk:** survives an agent restart, but Docker's log files already hold the same lines. It would mean a second plaintext copy of the logs and a file format to look after.
- **Keep only a position file on the agent's disk:** avoids resending history after a restart, but a crash between storing a line and saving the position still causes repeats, so the hub's check would be needed anyway. Losing the file would bring the repeats back.
- **A sequence number given by the agent:** cheap to compare, but the numbers start again when the agent restarts unless they are saved, and restarting is the main case.
- **A unique index in the store:** lets SQLite refuse repeats, but it cannot be created on a store that already holds repeats, and it adds a second large index. The existing index already finds the few lines with the same container, host and time.
- **Treat equal container, time and text as a repeat:** no counting, but it drops real lines.
- **Drop the oldest lines when memory is full:** the agent never stops reading, but it loses lines that Docker would have kept.
- **Keep trying after a refusal:** would recover by itself if the refusal were a mistake, but a revoked agent would knock for ever, and the hub writes a line for each refusal.

## Consequences
- Easier: the hub or the link can go away and lines arrive afterwards. Both programs can be updated in any order. An agent restart stores nothing twice. The agent needs no disk for lines, and the store needs no new schema.
- Harder: each line costs the hub one extra lookup. After an agent restart everything Docker still has is sent again, so with large Docker logs new lines arrive late until the hub has skipped the old ones.
- We live with: lines are lost if Docker deletes them before the agent reads them, through log rotation or because a container is removed, while the agent is stopped or its 16 MiB is full. The same goes for a container that stops and is not started again while the agent is down, because the agent reads only running containers when it starts. One chatty container can fill the memory that all containers share. A container that is renamed, or a host that is given another name, counts as new, so its history is stored again after an agent restart. Lines that the hub deleted for their age (ADR 0033) and Docker still has come back after an agent restart, until the next hourly clean-up. A confirmed line can still be lost in a power cut (ADR 0008), and an agent that restarts with the machine sends it again if Docker still has it and the container is running.

## Revisit when
- After an agent restart, new lines take more than a minute to reach the hub.
- The agent reaches its 16 MiB limit in an outage shorter than ten minutes.
- Lines deleted for their age and brought back by an agent restart get in someone's way.
- A log source other than Docker is added that does not keep its own lines.
