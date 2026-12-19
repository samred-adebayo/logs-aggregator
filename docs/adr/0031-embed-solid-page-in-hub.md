# 0031. Serve the web page as a SolidJS app, compiled to static files and embedded in the hub

- Status: accepted
- Date: 2026-12-19

## Context
Phase 5 in docs/PLAN.md needs a page where the owner picks a container and reads its stored lines. Decision 4 in docs/PLAN.md said "Go templates plus HTMX, no separate frontend app", but it was never written up as an ADR and nothing was built on it. The owner builds a lot with Solid and has their own Solid component library, whose components are copied into a project as source, and wants the page built from it. ADR 0017 fixes the hub as one program in one container, so the page may not bring a second process. ADR 0030 gives the hub a JSON API a page can read, and ADR 0049 lets it ask for the newest lines first. People who only build or run the hub should not need a JavaScript toolchain.

## Decision
The page is a plain client-side SolidJS app in `web/`, written in TypeScript and built with Vite+ into static files. The compiled files in `web/dist` are committed and embedded in the hub binary with Go's `embed`. The hub serves them on the same address as the JSON API, and the page gets its data only from that API.

- There is no server-side rendering. Node is needed only to change or test the page, never to build or run the hub.
- CI rebuilds the page and fails if the result differs from the committed files. A separate CI job builds and tests the Go code without running Node.
- Components from the owner's library live in `web/src/components/ui` as source, not as a package. Tool and package versions follow that library's, pinned exactly, and no package may run a script when it is installed.
- Log text reaches the page only as text nodes, and a Content-Security-Policy allows scripts, styles, fonts and connections from the hub only. A component that needs a looser policy is changed or left out.
- The chosen container is in the page's address (`/?host=…&container=…`), so a reload and the Back button work without a router package.
- Page files are served to any loopback `Host`, without the API's cross-site check: they hold no log data, and with the check a link from another site could not open the page. `/api/` keeps every check.

## Alternatives considered
- **Go templates plus HTMX:** no JavaScript build and a very small dependency list, but it cannot use the owner's Solid components, and the owner would be working outside the tools they know.
- **SolidStart or another server-rendering setup:** needs a Node process next to the hub, against ADR 0017, and gives a one-user log viewer nothing it needs.
- **The page as its own static site or container:** a second thing to deploy, version and secure, and it would need cross-origin access to the API, which ADR 0030 refuses.
- **Building the page before `go build` instead of committing it:** no compiled files in the repository, but every `go build`, `go test` and CI job would need Node first, and a plain clone would not compile, because `embed` needs the files to exist.
- **The component library as an npm package:** updates would be one command, but the library is made to be copied, and copies can be changed here freely.

## Consequences
- Easier: the page is built from parts the owner already knows; a richer page and live tail need no new approach; deploying stays one binary in one container; `go build` works from a plain clone.
- Harder: the repository now has two toolchains, and an npm dependency tree to keep updated. Whoever changes the page must rebuild and commit `web/dist`, and two branches that both change it will conflict there and must rebuild.
- We live with: compiled files in diffs and in history, and about 640 KB of fonts in the binary; copied components that do not receive the library's fixes by themselves; a page that shows nothing without JavaScript.

## Revisit when
- The compiled script in `web/dist` passes 1 MB.
- Conflicts in `web/dist` hold up more than two pull requests in a month.
- The page has to work without JavaScript, or be reached by a client that cannot run it.
