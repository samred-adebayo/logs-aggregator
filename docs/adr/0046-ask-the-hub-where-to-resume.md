# 0046. Ask the hub for a container's newest stored time, and resume reading one second before it

- Status: superseded by 0053
- Date: 2026-12-18

## Context
ADR 0035 makes the agent resend every line until the hub confirms it, and makes the hub store a repeat once. After an agent restart, the agent reads again everything Docker still has for each running container, and the hub skips each repeat with one lookup. On the VPS the agent restarts on every update (ADR 0017), so with large Docker logs new lines arrive late until the hub has worked through the old ones. ADR 0035 named this cost, and "new lines take more than a minute to reach the hub" as the signal to look again.

The hub already knows how far it got: it holds the lines. The agent knows each container's name, host and ID before it opens the logs. What makes the question delicate: the store indexes `(container, host, ts, id)` and not the container ID (ADR 0018, ADR 0008). Docker may or may not include lines stamped exactly at the `since` time it is given. Lines of one container are not always in strict time order across stdout and stderr. Any answer that is too late loses lines for good. An answer that is too early only costs repeats, which the hub already skips.

This decision adds a call to the link. It does not supersede ADR 0035: resending, keeping lines in memory and recognising repeats stay as decided there. It narrows one sentence of it, what an agent rereads after a restart, in watch mode with a hub.

## Decision
When the agent opens a container for the first time in a run, it asks the hub for the newest time it holds of that container, and starts reading Docker's log one second before that time. Without an answer it reads from the start, as before.

- **The call:** `Hub.Resume(ResumeRequest) returns (ResumeReply)`, a unary call on the agent's current connection, with the agent's key as on every call. The request names the container, its ID, and the host. Over TLS the hub ignores the host in the request and uses the enrolled one (ADR 0036).
- **The answer:** the time of the newest line the hub holds of that container name on that host, but only when that line has the container ID asked about. Otherwise, or when the hub holds none, the reply has no time and the agent reads from the start. The hub finds it with one seek on the existing index. There is no new index and no schema change.
- **The margin:** the agent reads from the answer minus one second, so that lines stamped at exactly that time, and lines slightly out of time order, are read again. The hub skips those as repeats.
- **When the hub is away:** the agent waits for the link to be up and then asks. A call cut by a lost connection is asked again on the next one. A hub that cannot answer (an older hub, or a store error) makes the agent read from the start, with one message.
- **Scope:** only watch mode with a hub (`agent -hub … ` with no container argument). Single-container mode and the printer are unchanged.

## Alternatives considered
- **Keep reading everything, as ADR 0035 does:** nothing to build, but every update makes new lines late in proportion to Docker's log size.
- **A position file on the agent's disk:** rejected in ADR 0035. It needs a file format, and a crash between storing and saving still causes repeats. The hub's lines are already the truth about what is stored.
- **An index on the container ID, to answer for any ID:** also answers correctly when another container of the same name has newer lines. But ADR 0018 keeps IDs out of indexes, because such an index grows with every deploy. Like the index ADR 0033 turned down, it slows every insert and needs an upgrade that blocks the first start on a large file.
- **Ask by container name only:** simpler, and right in the usual case, because a re-created container's lines come after its predecessor's. But a clock that went back would make the agent skip a new container's lines. The ID check turns that case into a full read instead.
- **Resume at exactly the answer, with no margin:** rereads less. But it depends on Docker including lines at exactly `since`, which is not promised, and on strict time order, which does not hold between stdout and stderr.
- **One call at connection time that returns every container's position:** one round trip instead of one per container. But the hub would have to list every pair of the host, and containers that start later would still need a separate question.
- **Fall back to a full read after a few seconds when the hub is away:** lines start moving into the agent's memory sooner. But a hub that restarts together with the agent, the usual update, would then always take the slow path.

## Consequences
- Easier: an agent update no longer makes new lines late, however much history Docker keeps. Each answer costs the hub one index seek. Lines that the hub deleted for their age (ADR 0033) stop coming back after an agent restart, unless every line of that container was deleted.
- Harder: the agent does not read a container until the hub has answered, so while the hub is away at start, lines wait in Docker's files instead of the agent's memory. There is one more call to keep compatible. The hub answers one question per container at every agent start.
- We live with: a line written more than one second out of time order, before the hub's newest stored line of that container, and not yet stored when the agent stopped, is not read again. The same holds for lines Docker stamps before `since` but returns after it. Twin lines split around such an out-of-order line can get a different occurrence than on a full read, so one of them can be stored twice. A container re-created under the same name while the agent was down is read from the start, and its repeats are skipped one by one as before. `agent <name>` still reads from the start.

## Revisit when
- After an agent restart, new lines still take more than a minute to reach the hub.
- A line that Docker still had is found missing after an agent restart.
- An agent's start makes more than 500 `Resume` calls, or they take more than ten seconds together.
- A log source other than Docker is added, whose order or `since` filter differs.
