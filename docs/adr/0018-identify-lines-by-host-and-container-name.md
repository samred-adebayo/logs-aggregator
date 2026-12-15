# 0018. Identify a log line by host and container name; carry container ID, image and compose project and service

- Status: accepted
- Date: 2026-12-15

## Context
docs/PLAN.md listed labels as open: what identifies a line besides its time, its stream and its text. The answer shapes storage, queries and the UI. Today a line carries only the container's name (`string container = 2` in `proto/logsv1/logs.proto`, ADR 0007). The agent reads only the name from a container inspect, and only the ID from a start event or a container list. The storage plan for #8 stopped on this question. Deciding after storage is built would mean a new wire field and a new storage schema, with old rows missing values.

The forces are these. v1 is one VPS, and its UI filters by container and time. Several VPSs (several agents, one hub) is a later item, and this decision must not make it harder. Container names are unique on one Docker daemon only, so two hosts can each have a `web`. A container that is re-created (a new `docker compose up` after an image change, or `docker rm` then `docker run --name` again) keeps its name but gets a new ID. A restart keeps both. Following Loki's "index labels, not text", the fields we index and filter on should have few values that last a long time. Values that change on every deploy, or that are unique per container, are worth storing but not worth indexing.

## Decision
A line is identified by two **labels**, which storage indexes and the UI filters on: the **host** and the **container name**. A line also carries four **attributes**, which are stored and shown but not indexed: the **container ID**, the **image**, the **compose project** and the **compose service**. Anything else stays off the line.

- **Host: carried, a label.** It is the agent's name for its Docker host: a value given to the agent, defaulting to the daemon's own name (`Name` from the Engine API's system info). Container names are unique per daemon only, so (host, container name) is what names one app's logs once there are several VPSs. With one VPS it is the same on every line, which costs a few bytes per line and nothing else. The agent's own hostname is not used, because inside a container it is the agent's container ID.
- **Container name: carried, a label.** It is what a person knows an app by, what `docker logs` takes, and what the v1 UI filters on. It is the leading-slash-trimmed `Name` from the container inspect, as today.
- **Container ID: carried, an attribute.** It is the only way to tell two containers that had the same name apart. It is unique per container and changes on every re-create, so it is never a label.
- **Image: carried, an attribute.** It is the image reference the container was created from (the inspect response's `Config.Image`, such as `myapp:1.4`). It answers "which deploy wrote this line", but its value changes with every release, so it is not indexed.
- **Compose project: carried, an attribute.** It comes from the container label `com.docker.compose.project` in the inspect response's `Config.Labels`, and is empty for containers not started by Compose. It groups an app's containers, but v1 has no query that needs it.
- **Compose service: carried, an attribute.** It comes from the container label `com.docker.compose.service`, and is empty outside Compose. It is the name a Compose user thinks in, but the container name already says it on one host (`<project>-<service>-<n>`), and not every container has one.

**Re-created containers.** A container re-created under the same name continues that name's history: filtering by host and container name shows the old container's lines and the new one's in time order, as one history. Each line's container ID shows which run wrote it. A restart keeps the ID and changes nothing.

**One VPS now, several later.** With one VPS, the host label is constant and every query is in effect by container name. When a second agent connects, its lines arrive with a different host. Nothing stored before has to change, and container names that clash across hosts stay apart.

## Alternatives considered
- **Container name only, as today:** enough for one VPS. But two hosts with a `web` container would merge into one history, and adding the host later would leave every stored row without one.
- **Container ID as the identity:** exact, but every re-create would start a new history for the same app. The UI would have to group IDs back by name anyway, and an index on IDs grows with every deploy.
- **Compose service (or project and service) as the identity:** matches how Compose users think, but containers not started by Compose have neither, so the container name would still be needed as a fallback.
- **Every Docker label of the container, as a free-form map:** the most flexible, as in Loki. But users' labels can hold values unique per build (commit SHAs, timestamps) that make an index grow without bound, a map is hard for storage to index, and labels sometimes hold secrets that would then be sent and stored with every line.
- **Host sent once per stream (gRPC metadata) instead of on every line:** fewer bytes on the wire. But a `Line` would no longer say where it came from, so every consumer (the store, the live tail, a later forwarder) would need the stream it arrived on. A field on the line is simpler, and Phase 8 can still make the hub check it against the agent's credentials.

## Consequences
This decision changes no code. The changes it calls for are made by the issues that need them:
- `proto/logsv1/logs.proto`: `Line` gains `string host = 5`, `string container_id = 6`, `string image = 7`, `string compose_project = 8` and `string compose_service = 9`. Numbers 1 to 4 keep their meaning, no number is reused or renumbered, and an empty string means unknown. Lines from an agent built before the change arrive with all five empty, and the hub accepts them.
- What the agent must read from Docker that it does not read today: from the container inspect it already calls, the container's ID, `Config.Image` and the two keys `com.docker.compose.project` and `com.docker.compose.service` in `Config.Labels` (today it reads only `Name`); and, once at start when no host is given, the daemon's `Name` from system info (today it calls no system endpoint). Every one is a read endpoint, as ADR 0002 requires. Events keep being read for the container ID only.
- What storage has to index: host, container name and time, enough to answer "lines of container X on host H since time T" in time order. It stores the container ID, image, compose project and compose service with each line but does not index them. Text is not indexed (full-text search is a later item).
- Easier: several VPSs need no new field and no migration. The UI can show which deploy wrote a line. Re-created containers keep one history.
- Harder: every line carries about 100 more bytes on the wire and in storage (the 64-character ID most of all). The agent has to take the attributes from the inspect it already makes, and keep them per container.
- We live with: two different apps that use the same container name on the same host, one after the other, share a history, told apart only by container ID and image. The host is whatever the agent says until Phase 8 ties agents to credentials. Filtering by image or compose service needs a new index first.

## Revisit when
- A query the UI needs (for example "all containers of compose project P") is slow on one VPS's real data because the field is not indexed.
- Phase 8's agent auth gives each agent an identity, so the host could come from the credential instead of the line.
- Per-line attributes make up more than a third of the stored size of one week of real logs.
- A second log source (files, journald) is added, whose lines have no container name or ID.
