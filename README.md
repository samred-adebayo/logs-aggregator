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
                                                        │ page + JSON
                                                     browser
```

- **Agent:** a Go program on the VPS. It follows container logs through the Docker Engine API and streams them to the hub over gRPC.
- **Hub:** a Go server. It receives the stream, stores the lines, and serves the web page: a SolidJS app that is compiled into the hub, so running the hub needs no Node and no extra files. New lines reach the browser live.

This is the design for v1. The page lists your containers, shows the lines of the one you choose for a time range, searches the stored lines for a text, in one container or all, and opens any line in full, with a layout for the laptop and one for the phone. A switch makes it follow new lines as they arrive. See [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) for what runs today.

## What v1 will do

- Follow every container on one VPS, including ones started later.
- Show stdout and stderr, with the container's name and the time.
- Live tail in the browser, and look back by container and time.
- Delete old logs after a set time.
- Keep the logs safe: an encrypted link, only known agents accepted, and no UI on the internet without a login.

## Not yet

- More than one server
- A full-text index: a search reads the stored lines one by one
- Log sources other than Docker (files, journald)
- Alerts and notifications
- Hiding secrets that apps print by mistake
- Container CPU and memory (the first thing after v1, which is logs only; traces are not planned)

## A note on security

The agent needs the Docker socket, and access to the Docker socket amounts to root on the server. Mounting it read-only (`:ro`) doesn't change that. Logs can also hold secrets that apps print by accident, so treat the hub's storage as sensitive.

The link between agent and hub is encrypted when you start the hub with `-tls-file <path>` and the agent with `-key-file <path>`; then both accept any address, and only agents the hub has enrolled can send ([ADR 0036](docs/adr/0036-enrol-agents-with-join-token-and-pinned-certificate.md)). Without those flags the link is plaintext and both ends accept loopback addresses only. The hub makes its own certificate and the agent pins its fingerprint, so there is no domain or certificate authority to set up. Three files are secret and must be guarded, ideally on mounted volumes: the hub's TLS file (whoever copies it can pose as the hub), each agent's key file (whoever copies it can act as that agent until it is revoked) and the hub's store. Nothing rotates by itself. Still do not publish the hub's gRPC port to the internet: strangers can reach it, and there is no rate limit.

The page asks for a password once you set one ([ADR 0037](docs/adr/0037-log-in-to-the-hub-with-one-password.md)). Without one it answers only on the hub's own machine.

1. `hub password -password-file login` asks for a password twice (at least 12 characters) and writes a hash of it to the file `login`. Use one that a password manager made.
2. Start the hub with `-password-file login`. Now `-web` may be any address, such as `-web 0.0.0.0:7071`.
3. To change the password, run the first command again and restart the hub.

**The hub speaks plain HTTP.** From any other machine, put something in front of it that adds HTTPS, such as a tunnel or a reverse proxy, and don't publish the `-web` port itself: over plain HTTP the password and the logs could be read on the way, and browsers don't keep the login. The page itself refuses to send the password over plain HTTP, except on the hub's own machine. What stands in front must pass on the `Host` header unchanged. A login lasts 30 days or until the hub restarts. After 5 wrong passwords in a row the hub makes everyone wait before it looks at another, up to 30 seconds. So someone who keeps guessing can keep you from logging in for as long as they go on, but not log out a browser that is already in.

## Run it

[docs/DEPLOY.md](docs/DEPLOY.md) puts both programs on one server with Docker Compose and covers HTTPS, updating and going back. A setup script, [deploy/setup.sh](deploy/setup.sh), does the install and asks only for the page's password; an update script, [deploy/update.sh](deploy/update.sh), updates or goes back with one command, and copies the store first when the new version changes its format. The same steps by hand are in the guide too.

## Status

The images, the compose file and the deploy guide of Phase 9 are built ([ADR 0038](docs/adr/0038-publish-images-to-github.md)): pushing a version tag publishes one image for the hub and one for the agent. `hub -version` and `agent -version` print the version. Phases 4, 6, 7, 8 (the encrypted link and enrolled agents, and the page's login) and 10 are built: when the hub or the link goes away the agent keeps up to 16 MiB of unsent lines in memory, reconnects with a growing wait (250 ms up to 15 s) and resends them, and the hub stores a repeated line once, so restarting the agent does not store its history twice (an agent that the hub refuses, or whose hub certificate is not the pinned one, still exits with 1); the hub stores lines and deletes the ones older than `-retention` (30 days by default, so the first start after upgrading deletes older lines; `-retention 0` keeps everything, `-retention 14d` or `-retention 36h` set another age). `-max-size 5GiB` (whole `MiB` or `GiB`, at least `64MiB`; off by default) also keeps the store under that size: the hub checks every minute and deletes the lines it stored first, across all containers, while the store uses more. The hub serves the web page on `127.0.0.1:7071` (`-web`): open `http://127.0.0.1:7071` on the hub's machine, choose a container, and it shows its newest 500 lines, with a "Load older lines" button above them. Above the list you choose how far back to look (the last 15 minutes, hour or 24 hours, or times of your own) and whether long lines wrap. Click a line to see all of it beside the list, with JSON as a tree you can open and close; the up and down arrows go to the line before and after, and Esc closes it. In a window narrower than 760 px the page has its phone layout: the containers and the lines are separate screens, and a line opens in a sheet from the bottom. To open it from a phone or another machine, set a password and put HTTPS in front of the hub, as the security note above says. While the store is empty the page shows the commands that connect an agent, and when the hub does not answer it keeps the lines it has and tries again by itself. "Go live" follows the container: new lines appear at the bottom within a second, in every open tab. Scrolling up or opening a line pauses it, and a button counts what arrived meanwhile and takes you there. After a lost connection it adds the lines it missed; after a restart of the hub it starts again from the newest lines and says so. A tunnel or proxy in front of the hub must pass a long answer on as it comes, or lines arrive late. The page reads the hub's JSON API, which `curl` can use too: `curl -s http://127.0.0.1:7071/api/containers` lists the containers that have lines, and `curl -s 'http://127.0.0.1:7071/api/lines?container=<name>&limit=20'` returns a page of one container's lines, and adding `order=newest` returns the newest lines first (`curl -s 'http://127.0.0.1:7071/api/lines?container=<name>&order=newest&limit=20'`), with `next` going back in time. `go run ./cmd/hub -db logs.db` stores what arrives, and `go run ./cmd/hub query -container <name> -since <RFC 3339 time> -n 100` reads it back, also after a restart. `go run ./cmd/agent -hub 127.0.0.1:7070` sends lines to it (without `-hub` the agent prints locally as before). Without `-tls-file` and `-key-file` the link is not encrypted, so both ends accept loopback addresses only. To encrypt it: start the hub with `go run ./cmd/hub -tls-file hub.pem -addr 0.0.0.0:7070` (it creates `hub.pem`, mode 0600, on first start and reuses it); on the hub's machine make a one-time token with `go run ./cmd/hub token -tls-file hub.pem > token` (it works once and for one hour; keep the file private); copy it to the agent's machine and start the agent with `go run ./cmd/agent -hub <hub address>:7070 -key-file agent.key -token-file token` (or put the token in `LOGS_AGGREGATOR_TOKEN`, which `docker inspect` can show, so the file is safer). The agent swaps the token for its own key, saves it in `agent.key` and from then on needs no token. Lines are then stored under the host name the agent enrolled with, whatever the line says. `go run ./cmd/hub revoke <host>` shuts that agent out from its next connection (an open connection lasts until it ends; restart the hub to end it now). To let a revoked host back in, delete its key file and give it a new token. The first start of a hub with this change upgrades the store file to schema version 2, and an older hub refuses the upgraded file, so copy the file first if you may go back. `go run ./cmd/agent` follows every container, including ones started later and restarts, and `go run ./cmd/agent <container>` follows one. Each line has Docker's timestamp, the stream (stdout or stderr) and the name of its container. On the wire it also carries the host, the container's ID, its image and its Compose project and service; the printed format does not show them. The roadmap, scope and open decisions are in [docs/PLAN.md](docs/PLAN.md). How the parts fit, and what is not built yet: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md). Big decisions are recorded in [docs/adr/](docs/adr/).

To change the page you need [Vite+](https://viteplus.dev) (`vp`), which brings Node: `vp -C web install`, then `vp -C web dev` serves it with a hub running beside it, and `vp -C web check`, `vp -C web test` and `vp -C web build` check, test and compile it. Commit `web/dist` with the change. The page's fonts, OpenMono and OpenMono Kinky, are under the SIL Open Font License (`web/src/fonts/OFL.txt`).

This is a Go project I build with ghostrider in ship mode: its factory builds each issue from a plan I approved. When I want to write an issue myself, it gets the `mode:learn` label and the Tutor teaches me through it. I explain each part back, in my own words, in `LEARNING.md`. It is built for my own server first, and written so it can be open-sourced later.
