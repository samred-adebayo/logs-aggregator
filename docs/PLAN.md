# loghub: project plan

> **Working name.** Pick the real name before this goes public, and avoid "Loki": that is Grafana's product.
> The top section ("What it is") can be the repo's README for now. The rest belongs in `docs/PLAN.md` once there is code.

## What it is

A small, self-hosted log aggregator for people who deploy apps with Docker on a VPS.

- An **agent** runs on the server, follows the logs of your Docker containers and streams them out.
- A **hub** receives them, stores them and serves a web page.
- You read and search your apps' logs, live or from earlier, **without logging into the server.**

It aims to be light: one small agent, one hub, no Elasticsearch, no Grafana stack.

Status: planning. Nothing built yet.

## Why

I deploy my apps (a SolidJS frontend, Go backends, and whatever I add next) as Docker containers on a VPS and expose them through a Cloudflare Tunnel. Today, finding out what an app is doing means SSH-ing in and running `docker logs`. I want to open a page and see it.

It is also a learning project. I write every line myself, in ghostrider's learn mode, to learn gRPC streaming, Go with HTMX, the Docker Engine API, and how log systems really work.

## Who it's for

- **Now:** me, on my own VPS and my own apps.
- **Later:** anyone running Docker containers on a server who wants their logs somewhere readable, without a heavy stack. It should be open-sourceable, so nothing in it may assume my setup (Cloudflare, my app names, my server).

## The shape

```
   VPS                                   wherever the hub runs
  ┌──────────────────────────┐          ┌──────────────────────────┐
  │ containers ─► Docker API │          │  hub                     │
  │                  │       │  gRPC    │   receive ─► store       │
  │               agent ─────┼─stream──►│      │         │         │
  └──────────────────────────┘          │      └─► live ─┴► web UI │
                                         └──────────────▲───────────┘
                                                        │ HTML + HTMX
                                                     browser
```

- **Agent:** a Go binary on the VPS. Uses Docker's Go SDK to follow container logs. Streams them to the hub over gRPC.
- **Hub:** a Go server. Receives the stream over gRPC, saves the lines, and serves the UI with Go's `html/template` and HTMX. New lines reach the browser over Server-Sent Events or WebSocket, with no hand-written JavaScript.

## Scope

**v1 (useful to me):**
- follow every container on one VPS, including ones started later;
- see stdout and stderr, with the container's name and the time;
- live tail in the browser;
- look back at earlier logs, filtered by container and time;
- old logs deleted after a set time;
- encrypted link and an authenticated agent; the UI is never open to the internet without a login.

**Later:**
- several VPSs (several agents, one hub);
- full-text search;
- log sources other than Docker (files, journald);
- alerts ("tell me when app X logs an error");
- hiding secrets that apps print by mistake (redaction);
- packaging for other people: releases, a sample compose file, docs.

**Not planned:**
- metrics or traces (logs only);
- replacing Loki or ELK at large scale.

## Decisions

Big or hard-to-undo choices get an ADR in `docs/adr/`, written by me when the issue that forces the choice comes up.

**Already made (to be written up as ADRs, so the reasons are recorded):**
1. Push, not pull: an agent on the VPS sends; the hub never logs into the server.
2. gRPC streaming between agent and hub.
3. Docker (the Engine API through the Go SDK) is the first log source.
4. The hub serves its own UI: Go templates plus HTMX, no separate frontend app.
5. Go for both agent and hub.

**Still open (each one an ADR):**
- **Storage:** SQLite or BadgerDB (or something else)? Decided by the questions I'll ask of the data.
- **Delivery guarantee:** when the link drops, are lines lost, or resent (and possibly duplicated)? Where does the agent buffer, and how much?
- **Agent auth and encryption:** TLS plus a token, or mutual TLS?
- **Where the hub runs:** on the same VPS, on another server, or at home?
- **Reaching the hub through Cloudflare:** does a long-lived gRPC stream work through my Tunnel, or does the agent connect another way? **Check this early**: the answer can change the transport.
- **Live tail to the browser:** SSE or WebSocket?
- **Labels:** what identifies a line (host, container name, image, compose service)? It shapes storage, queries and the UI.
- **Retention:** by age, by size, or both?
- **Repos:** agent and hub in one repo (sharing the `.proto` contract) or two?
- **Licence** before going public (MIT, Apache-2.0, AGPL, …).

## Roadmap

Each phase becomes one or more learn-mode issues. The Tutor turns each issue into milestones. "Done when" is something I can run and see.

**Phase 0: set up.** A new Go repo, `/ghostrider:setup learn`, CI running `go vet` and `go test`.
- Learn: Go modules, the harness's learn-mode loop.

**Phase 1: read one container's logs locally.** Point the agent at a running container and print its lines.
- Done when: a test container's output appears, stdout and stderr told apart; stopping the container ends the agent cleanly.
- Learn: the Docker Engine API, the logs stream format, `context` and cancellation.

**Phase 2: follow every container.** Including ones that start after the agent does, and ones that restart.
- Done when: starting a new container makes its lines appear without restarting the agent.
- Learn: Docker events, goroutines, clean shutdown.

**Phase 3: hub receives a stream.** The agent streams to a hub that prints what arrives.
- Done when: lines typed into a test container show up in the hub's output.
- Learn: Protocol Buffers, gRPC streaming kinds, the `.proto` as a contract.
- ADR: one repo or two.

**Phase 4: store and look back.** The hub saves lines and answers "last N lines of container X since time T", even after a restart.
- Learn: the chosen store, indexes, batching writes.
- ADR: storage; labels.

**Phase 5: web UI.** A page that lists and filters stored logs.
- Learn: `html/template`, HTMX requests and swaps.

**Phase 6: live tail.** New lines appear in the open page as they arrive, in every open tab.
- Done when: two browser tabs both show a new line within a second.
- Learn: SSE or WebSocket, fan-out to many watchers, what to do with a slow watcher.
- ADR: SSE vs WebSocket.

**Phase 7: don't lose lines.** Kill the link or the hub for a minute; when it comes back, the lines from that minute arrive.
- Learn: reconnecting with backoff, buffering, at-least-once delivery, duplicates.
- ADR: delivery guarantee.

**Phase 8: secure it.** Encrypted link, only my agent accepted, UI behind a login.
- Learn: TLS in Go and gRPC, token or mTLS auth.
- ADR: agent auth; UI auth (built-in or in front, such as Cloudflare Access).

**Phase 9: deploy for real.** The agent as a container on my VPS, the hub where ADR "where the hub runs" says, reachable through my setup.
- Done when: I read my real apps' logs from my laptop without SSH.
- ADR: where the hub runs; reaching it through Cloudflare.

**Phase 10: retention.** Old lines are deleted on schedule and the store stops growing.
- ADR: retention.

**Phase 11: ready for others.** A README written for strangers, configuration without my defaults, a sample compose file, release binaries or an image, a security section, a licence.

## Security, from day one

- Logs never leave the server unencrypted, and the hub accepts only agents it knows.
- **The Docker socket is root.** An agent that can reach it can control every container. Mounting the socket `:ro` does not change that: it is read-only as a file, not as an API. Say so plainly in the docs.
- Apps print secrets by accident (tokens, connection strings). Until redaction exists, treat the hub's storage as sensitive.
- The UI never faces the internet without auth.

## How I build it with ghostrider

- The repo is in **learn mode**: I write the code and tests, and no agent writes them.
- Each phase becomes issues (`/ghostrider:issue`, pasted into GitHub by me in learn mode), each with a goal, acceptance criteria and learning goals.
- `/tutor plan N` gives each issue its milestones. `/tutor` hints when I'm stuck, reviews my code, and runs the debrief for `LEARNING.md`.
- I write the ADRs. A step counts as learned when I can explain it back.
- Ghostrider logs what its agents do in `.runs/events.jsonl` (JSON Lines). That is a handy sample of structured logs while building.

## Reading

- grpc.io: "Core concepts" (the four kinds of RPC, streaming), and the Go "Basics" tutorial.
- protobuf.dev: the proto3 language guide.
- docs.docker.com: Engine API reference, "Get container logs" (and its note on the stream format) and "Monitor events"; "Develop with Docker Engine SDKs".
- htmx.org: the docs, and the SSE extension.
- MDN: "Using server-sent events".
- sqlite.org: "Write-Ahead Logging" and "FTS5". The BadgerDB README, to compare.
- Grafana Loki docs: the labels page, for the "index labels, not text" idea.
- Cloudflare docs: Cloudflare Tunnel, and its gRPC support.
- Jay Kreps, "The Log: What every software engineer should know about real-time data's unifying abstraction" (2013).
- Martin Kleppmann, *Designing Data-Intensive Applications*, chapter 3, "Storage and Retrieval".
