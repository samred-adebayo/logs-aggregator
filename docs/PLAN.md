# logs-aggregator: plan

What the project is and how it works: see the [README](../README.md); what is built today is in [ARCHITECTURE.md](ARCHITECTURE.md). This file holds who it is for, the scope, the decisions, the roadmap and the reading list.

## Who it's for

- **Now:** me, on my own VPS and my own apps.
- **Later:** anyone running Docker containers on a server who wants their logs somewhere readable, without a heavy stack. It should be open-sourceable, so nothing in it may assume my setup (Cloudflare, my app names, my server).

## Scope

**v1 (useful to me):**
- follow every container on one VPS, including ones started later;
- see stdout and stderr, with the container's name and the time;
- live tail in the browser;
- look back at earlier logs, filtered by container and time;
- old logs deleted after a set time;
- encrypted link and an authenticated agent; the UI is never open to the internet without a login.

**Later:**
- container CPU and memory (the first thing after v1; v1 is logs only, decided 2026-12-14);
- several VPSs (several agents, one hub);
- a full-text index, so that a search need not read the stored lines one by one;
- log sources other than Docker (files, journald);
- alerts ("tell me when app X logs an error");
- hiding secrets that apps print by mistake (redaction);
- packaging for other people: releases, a sample compose file, docs.

**Not planned:**
- traces; v1 is logs only, and container CPU and memory come later (above);
- replacing Loki or ELK at large scale.

## Decisions

Big or hard-to-undo choices get an ADR in `docs/adr/`, drafted in the plan of the issue that forces the choice, and accepted when I approve that plan.

**Already made (to be written up as ADRs, so the reasons are recorded):**
1. Push, not pull: an agent on the VPS sends; the hub never logs into the server.
2. gRPC streaming between agent and hub. See [ADR 0007](adr/0007-stream-lines-to-hub-over-grpc.md).
3. Docker (the Engine API through the Go SDK) is the first log source. See [ADR 0002](adr/0002-read-logs-through-docker-engine-sdk.md).
4. The hub serves its own UI: a SolidJS app in `web/`, compiled to static files that are committed and embedded in the hub binary, so only changing the page needs Node. See [ADR 0031](adr/0031-embed-solid-page-in-hub.md).
5. Go for both agent and hub.
6. Agent and hub in one repo, sharing the `.proto` contract from `proto/logsv1`. See [ADR 0011](adr/0011-keep-agent-and-hub-in-one-repo.md).
7. A line is identified by its host and container name, and also carries container ID, image and compose project and service. See [ADR 0018](adr/0018-identify-lines-by-host-and-container-name.md).
8. Storage: one SQLite file, through the pure-Go modernc.org/sqlite driver. See [ADR 0008](adr/0008-store-lines-in-sqlite.md).
9. Deployment: the hub and the agent as two containers on the same VPS, the agent dialling the hub. See [ADR 0017](adr/0017-deploy-agent-and-hub.md).
10. Retention: the hub deletes lines by age, 30 days unless `-retention` says otherwise (`0` switches it off), in small batches once at start and then every hour, and reuses the freed space. An optional size limit (`-max-size`) is decision 15. See [ADR 0033](adr/0033-delete-lines-by-age.md).
11. The hub serves stored lines to the page as a JSON API over `net/http`, on a second listener, loopback only unless there is a password (decision 16). See [ADR 0030](adr/0030-serve-json-api-over-http.md).
12. Agent auth and encryption: the hub makes its own TLS certificate, an agent joins with a one-time token that carries that certificate's fingerprint and swaps it for its own key, and the host name comes from the agent's credential. See [ADR 0036](adr/0036-enrol-agents-with-join-token-and-pinned-certificate.md).
13. The agent keeps unsent lines in memory (up to 16 MiB), reconnects with a growing wait and resends them, and the hub stores a repeated line once. See [ADR 0035](adr/0035-deliver-lines-at-least-once-store-them-once.md).
14. The agent, in watch mode and in single-container mode with a hub, asks the hub for each container's newest stored time and resumes reading one second before it. See [ADR 0053](adr/0053-ask-the-hub-where-to-resume-in-both-modes.md).
15. Size limit: with `-max-size` (`512MiB`, `5GiB`; off by default; at least 64MiB) the hub deletes the lines stored first, across all containers, when the store's used size passes the limit. It checks at start and every minute. See [ADR 0043](adr/0043-limit-the-store-by-size.md).
16. UI auth: the login is built into the hub, with one password for one user. Its hash is in a file that `hub password` writes, and the sessions live in the hub's memory. See [ADR 0037](adr/0037-log-in-to-the-hub-with-one-password.md).
17. Live tail: the hub sends new lines to the page over Server-Sent Events. Storing never waits for a browser: a tab that falls behind is disconnected and catches up from the store. See [ADR 0032](adr/0032-stream-live-lines-over-sse.md).
18. Images: GitHub builds one image for the hub and one for the agent when a version tag is pushed, and the server pulls them. See [ADR 0038](adr/0038-publish-images-to-github.md).

**Still open (each one an ADR):**
- **Licence** before going public (MIT, Apache-2.0, AGPL, …). Settled in Phase 11.

## Roadmap

Each phase becomes one or more issues. The factory builds each from a plan I approve; an issue I want to write myself gets `mode:learn`, and the Tutor turns it into milestones. "Done when" is something I can run and see.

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
- ADR: storage. Labels are settled in [ADR 0018](adr/0018-identify-lines-by-host-and-container-name.md).

**Phase 5: web UI.** A page that lists and filters stored logs.
- Built: the container list, a container's lines for a time range, a search of the lines in one container or all, the details of a line, the phone layout, and messages for no lines and for a hub that can't be reached. Since the login (Phase 8) it can also be opened from another machine or a phone.
- Learn: Solid signals and components, Vite, Go's `embed`, Content-Security-Policy.
- ADR: the page's framework and how it ships, settled in [ADR 0031](adr/0031-embed-solid-page-in-hub.md).

**Phase 6: live tail.** New lines appear in the open page as they arrive, in every open tab.
- Done when: two browser tabs both show a new line within a second.
- Built: a "Go live" switch that follows the chosen container, pauses while you read, and catches up after a lost connection.
- Learn: SSE or WebSocket, fan-out to many watchers, what to do with a slow watcher.
- ADR: SSE vs WebSocket, settled in [ADR 0032](adr/0032-stream-live-lines-over-sse.md).

**Phase 7: don't lose lines.** Kill the link or the hub for a minute; when it comes back, the lines from that minute arrive.
- Learn: reconnecting with backoff, buffering, at-least-once delivery, duplicates.
- ADR: delivery guarantee, settled in [ADR 0035](adr/0035-deliver-lines-at-least-once-store-them-once.md).

**Phase 8: secure it.** Encrypted link, only my agent accepted, UI behind a login.
- Learn: TLS in Go and gRPC, token or mTLS auth.
- ADR: UI auth is settled, built into the hub: [ADR 0037](adr/0037-log-in-to-the-hub-with-one-password.md). Agent auth is settled, with the encrypted link: [ADR 0036](adr/0036-enrol-agents-with-join-token-and-pinned-certificate.md).

**Phase 9: deploy for real.** The agent as a container on my VPS, the hub as a second container on the same VPS ([ADR 0017](adr/0017-deploy-agent-and-hub.md)), its UI reachable through my setup.
- Done when: I read my real apps' logs from my laptop without SSH.
- Built: the images, a compose file, and a guide that CI follows, [DEPLOY.md](DEPLOY.md). A setup script, `deploy/setup.sh`, does the guide's install steps; the deployment itself is still to be run, by me.
- Deployment is decided in [ADR 0017](adr/0017-deploy-agent-and-hub.md).

**Phase 10: retention.** Old lines are deleted on schedule and the store stops growing.
- Retention is decided in [ADR 0033](adr/0033-delete-lines-by-age.md).

**Phase 11: ready for others.** A README written for strangers, configuration without my defaults, a sample compose file, release binaries or an image, a security section, a licence.

## Security, from day one

- Logs never leave the server unencrypted, and the hub accepts only agents it knows.
- **The Docker socket is root.** An agent that can reach it can control every container. Mounting the socket `:ro` does not change that: it is read-only as a file, not as an API. Say so plainly in the docs.
- Apps print secrets by accident (tokens, connection strings). Until redaction exists, treat the hub's storage as sensitive.
- The UI never faces the internet without auth.

## How I build it with ghostrider

- The repo is in ship mode. The factory plans, builds and verifies each issue, and I approve the plan and merge.
- Each phase becomes issues (`/ghostrider:issue`), each with a goal and acceptance criteria.
- A single issue gets `mode:learn` when I want to write it myself. For those, `/tutor plan N` gives the issue its milestones, `/tutor` hints when I'm stuck and reviews my code, and runs the debrief for `LEARNING.md`.
- ADRs come in the plans I approve. A part counts as understood when I have explained it back in `LEARNING.md`.
- Ghostrider logs what its agents do in `.runs/events.jsonl` (JSON Lines). That is a handy sample of structured logs while building.

## Reading

- grpc.io: "Core concepts" (the four kinds of RPC, streaming), and the Go "Basics" tutorial.
- protobuf.dev: the proto3 language guide.
- docs.docker.com: Engine API reference, "Get container logs" (and its note on the stream format) and "Monitor events"; "Develop with Docker Engine SDKs".
- docs.solidjs.com: "Intro to reactivity" and "Control flow"; vite.dev: "Building for Production"; pkg.go.dev: the `embed` package.
- MDN: "Content Security Policy (CSP)".
- MDN: "Using server-sent events".
- sqlite.org: "Write-Ahead Logging" and "FTS5". The BadgerDB README, to compare.
- Grafana Loki docs: the labels page, for the "index labels, not text" idea.
- Cloudflare docs: Cloudflare Tunnel, and its gRPC support.
- Jay Kreps, "The Log: What every software engineer should know about real-time data's unifying abstraction" (2013).
- Martin Kleppmann, *Designing Data-Intensive Applications*, chapter 3, "Storage and Retrieval".
