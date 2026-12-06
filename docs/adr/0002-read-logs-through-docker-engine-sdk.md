# 0002. Read container logs through the Docker Engine API with the official Go SDK

- Status: accepted
- Date: 2026-12-06

## Context
The agent's first job (Phase 1 in docs/PLAN.md) is to read a container's logs, with stdout and stderr told apart, and keep following them until the container stops. docs/PLAN.md already lists "Docker (the Engine API through the Go SDK) is the first log source" as decided but not written up. Issue #2 is where the code needs it: it adds the project's first dependency, and every later phase (following all containers through Docker events, streaming to the hub) is built on the same client. Choosing now, and writing down why, keeps later phases from re-opening it.

## Decision
The agent talks to the Docker daemon through the Engine API using the official Go SDK, module `github.com/moby/moby/client`, configured from the environment (`DOCKER_HOST` and related variables) with API version negotiation. Only one package (`internal/dockerlogs`) imports the SDK; the rest of the agent sees a small `LogSource` interface. Splitting the multiplexed stdout/stderr stream is our own code (`internal/logstream`), not the SDK's helper.

## Alternatives considered
- **The HTTP API directly, over the Unix socket:** no dependency, but we would hand-write what the SDK already does and keeps current: parsing `DOCKER_HOST`, TLS for remote daemons, API version negotiation, error types, and later the events endpoint. More code to own for no gain to users.
- **Running the `docker` command (`docker logs -f`):** needs the Docker CLI installed next to the agent (and in the agent's image), means managing a child process and its exit, and parsing its output. It also hides the API's errors behind CLI text.
- **Reading the log files on disk (`/var/lib/docker/containers/<id>/<id>-json.log`):** works only with the `json-file` logging driver, needs root access to Docker's data directory, has to handle rotation itself, and depends on an internal layout Docker does not promise to keep. It also cannot see container names or events without the API anyway.
- **The older `github.com/docker/docker` module:** the same client, but imported from the engine's whole module. The split `github.com/moby/moby/client` module is the client's home going forward and pulls in less.

## Consequences
- Easier: Phase 2 (Docker events, containers that start later) uses the same client; remote daemons and TLS come from the environment for free; the stdout/stderr split is ours and unit-tested without Docker.
- Harder: the agent now has a dependency tree to keep updated, and the SDK's API changes between releases; keeping it in one package limits how much a change touches.
- We live with: the agent needs access to the Docker socket (or a remote daemon endpoint), and **access to the Docker socket amounts to root on the host**. Mounting it `:ro` does not change that: it is read-only as a file, not as an API. Anyone who can run or replace the agent can control every container. The agent must only ever call read endpoints, and the docs must say this plainly.
- TTY containers (`docker run -t`) send logs without stdout/stderr framing; this decision does not cover them.

## Revisit when
- A second log source (files, journald) is being added, so the `LogSource` seam has to serve more than Docker.
- A host we deploy to refuses access to the Docker socket (for example rootless or managed container hosts), or a security review asks us to drop it.
- An SDK upgrade breaks the build in more than the `internal/dockerlogs` package, or two upgrades in a row need code changes.
