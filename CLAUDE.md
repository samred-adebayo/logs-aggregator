# logs-aggregator

<!-- Loaded into every session and every subagent, so every line costs attention and money.
     Write what isn't obvious: invariants, decisions and why, traps a newcomer falls into.
     Leave out directory tours and anything a linter already enforces. Keep it under ~100 lines. -->

## Harness

This project uses ghostrider. Its mode is in `.grd/mode.yaml` (small | ship | learn), and only the owner changes it.
In learn mode, no agent writes code or tests: teach, hint and review only.
In learn mode, load the `ghostrider:tutor` skill before answering any request for help, a hint, a review or code, and follow it for the rest of the session.
When asked to run the cycle, or to plan or build an issue, load the `ghostrider:cycle` skill first and follow it (`/ghostrider:cycle`, `/ghostrider:cycle plan N`, `/ghostrider:cycle build N`). Outside it, never commit, push, comment or label on the owner's behalf.
When asked what is waiting on the owner or what is building, load the `ghostrider:status` skill.
When asked to open, make or file an issue, load the `ghostrider:issue` skill and follow it.

## Conventions & architecture

- Stack:
- Rules a newcomer would get wrong:

## Verification

The commands that define "done". Run every one before calling work finished, and quote the output.

```
go test ./...
go vet ./...
go build ./...
vp -C web check
vp -C web test
vp -C web build
```

`vp` is Vite+ (https://viteplus.dev). After a change to the page, `vp -C web build` rewrites `web/dist`; commit it with the source, because the hub embeds it and CI refuses a difference.

## Setup

```
go mod download
vp -C web install --frozen-lockfile
```
