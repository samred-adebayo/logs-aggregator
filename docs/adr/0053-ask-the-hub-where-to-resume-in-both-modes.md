# 0053. Ask the hub where to resume in both agent modes, and read from one second before its answer

- Status: accepted
- Date: 2026-12-18

## Context
ADR 0046 made the agent ask the hub for each container's newest stored time and start reading Docker's log one second before it, so that an agent restart no longer makes new lines late. It limited that to watch mode with a hub, and said that single-container mode (`agent -hub … <name>`) still reads from the start. That limit was a choice of scope, not of design: single-container mode has the same problem, because after each restart the hub skips that container's whole history one repeat at a time before new lines arrive. This ADR supersedes ADR 0046. It keeps everything 0046 decided and widens the scope to both modes. ADR 0035 (resend until confirmed, store a repeat once) is unchanged.

## Decision
When the agent has a hub and opens a container for the first time in a run, in watch mode or in single-container mode, it asks the hub for the newest time the hub holds of that container, and starts reading Docker's log one second before that time. Without an answer it reads from the start.

- **The call:** `Hub.Resume(ResumeRequest) returns (ResumeReply)`, a unary call on the agent's current connection, sent with the agent's key like every call. The request names the container, its ID, and the host. Over TLS the hub ignores the host in the request and uses the enrolled one (ADR 0036).
- **The answer:** the time of the newest line the hub holds of that container name on that host, but only when that line has the container ID asked about. Otherwise, or when the hub holds no line of it, the reply has no time and the agent reads from the start. The hub finds it with one seek on the existing index. There is no new index and no schema change.
- **The margin:** the agent reads from the answer minus one second, so that lines stamped at exactly that time, and lines slightly out of time order, are read again. The hub skips those as repeats. Both modes use one shared constant and one helper for it.
- **When the hub is away:** the agent waits for the link to be up and then asks. A call cut by a lost connection is asked again on the next one. A hub that cannot answer (an older hub, or a store error) makes the agent read from the start, with one message.
- **Scope:** watch mode with a hub asks once per container per run, and reopens use the saved position. Single-container mode with a hub asks once per run, after inspecting the container and before reading it. If the question fails while the run is still live, the run ends with that error, as any other failure in that mode does. The printer (no `-hub`) never asks and reads from the start.

## Alternatives considered
- **Keep ADR 0046's scope, single-container mode reading from the start:** nothing to build, but every restart of a single-container agent rereads all of that container's history, and its new lines arrive late in proportion to Docker's log size.
- **Add a separate ADR beside 0046 without superseding it:** it would leave 0046's scope sentence in force, and the two records would contradict each other.
- **Make resuming opt-in with a new flag on single-container mode:** a new public flag to keep, and the default would stay slow for exactly the case this fixes.
- **In single-container mode, read from the start when the question fails:** the question fails only when the agent was refused, its client closed, or it is stopping, and reading is pointless in each of those cases.
- **The other options ADR 0046 turned down still stand turned down:** a position file on the agent's disk, an index on the container ID, asking by name only, resuming with no margin, one call for every container at connection time, and falling back to a full read after a few seconds when the hub is away. The reasons are those given in ADR 0046.

## Consequences
- Easier: restarting an agent in either mode no longer makes new lines late, however much history Docker keeps. Each answer costs the hub one index seek.
- Harder: a single-container agent does not read its container until the hub has answered, so while the hub is away at start, lines wait in Docker's files instead of the agent's memory. Running `agent -hub … <name>` no longer re-sends a container's whole history to the hub. Lines the hub deleted for their age (ADR 0033) stop coming back in this mode too, unless every line of that container was deleted.
- We live with: the losses ADR 0046 named, now in both modes. A line written more than one second out of time order, stamped before the hub's newest stored line of that container, and not yet stored when the agent stopped, is not read again. The same holds for lines Docker stamps before `since` but returns after it. Twin lines split around such an out-of-order line can get a different occurrence than on a full read, so one of them can be stored twice. A container re-created under the same name while the agent was down is read from the start.

## Revisit when
- After an agent restart in either mode, new lines still take more than a minute to reach the hub.
- A line that Docker still had is found missing after an agent restart.
- An agent's start makes more than 500 `Resume` calls, or they take more than ten seconds together.
- Someone needs to re-send a container's whole history to the hub, and there is no way to do it.
- A log source other than Docker is added, whose order or `since` filter differs.
