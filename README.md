# logs-aggregator

See what the apps on my VPS are doing without logging into the VPS.

A small, self-hosted log aggregator for apps deployed with Docker. An **agent** on the server follows your containers' logs and streams them to a **hub**, which stores them and serves a web page where you can follow them live or look back at what happened. It is meant to stay light: no Elasticsearch, no Grafana stack.

## Why

When something goes wrong with an app on my server, I have to SSH in and dig through `docker logs`. I want the logs to come to me instead: collected from every app I deploy there, and readable from another app.

## How it works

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

- **Agent:** a Go program on the VPS. It follows container logs through the Docker Engine API and streams them to the hub over gRPC.
- **Hub:** a Go server. It receives the stream, stores the lines, and serves the UI with Go templates and HTMX. New lines reach the browser live.

This is the design for v1. The web UI is not built yet; see [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) for what runs today.

## What v1 will do

- Follow every container on one VPS, including ones started later.
- Show stdout and stderr, with the container's name and the time.
- Live tail in the browser, and look back by container and time.
- Delete old logs after a set time.
- Keep the logs safe: an encrypted link, only known agents accepted, and no UI on the internet without a login.

## Not yet

- More than one server
- Full-text search
- Log sources other than Docker (files, journald)
- Alerts and notifications
- Hiding secrets that apps print by mistake
- Container CPU and memory (the first thing after v1, which is logs only; traces are not planned)

## A note on security

The agent needs the Docker socket, and access to the Docker socket amounts to root on the server. Mounting it read-only (`:ro`) doesn't change that. Logs can also hold secrets that apps print by accident, so treat the hub's storage as sensitive.

## Status

Phases 4 and 10 are built: the hub stores lines and deletes the ones older than `-retention` (30 days by default, so the first start after upgrading deletes older lines; `-retention 0` keeps everything, `-retention 14d` or `-retention 36h` set another age). The hub also serves a JSON API on `127.0.0.1:7071` (`-web`): `curl -s http://127.0.0.1:7071/api/containers` lists the containers that have lines, and `curl -s 'http://127.0.0.1:7071/api/lines?container=<name>&limit=20'` returns a page of one container's lines. The web page itself is not built. `go run ./cmd/hub -db logs.db` stores what arrives, and `go run ./cmd/hub query -container <name> -since <RFC 3339 time> -n 100` reads it back, also after a restart. `go run ./cmd/agent -hub 127.0.0.1:7070` sends lines to it (without `-hub` the agent prints locally as before). The link is not encrypted yet, so both ends accept loopback addresses only. `go run ./cmd/agent` follows every container, including ones started later and restarts, and `go run ./cmd/agent <container>` follows one. Each line has Docker's timestamp, the stream (stdout or stderr) and the name of its container. On the wire it also carries the host, the container's ID, its image and its Compose project and service; the printed format does not show them. The roadmap, scope and open decisions are in [docs/PLAN.md](docs/PLAN.md). How the parts fit, and what is not built yet: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md). Big decisions are recorded in [docs/adr/](docs/adr/).

This is a Go project I build with ghostrider in ship mode: its factory builds each issue from a plan I approved. When I want to write an issue myself, it gets the `mode:learn` label and the Tutor teaches me through it. I explain each part back, in my own words, in `LEARNING.md`. It is built for my own server first, and written so it can be open-sourced later.
