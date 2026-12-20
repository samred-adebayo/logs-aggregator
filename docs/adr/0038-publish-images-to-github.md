# 0038. Publish the images to GitHub's registry when a version tag is pushed

- Status: accepted
- Date: 2026-12-20

## Context
ADR 0017 runs the hub and the agent as two containers on one server, at a pinned version, and left open how the images get there. The server is small and busy with the apps whose logs it collects. The repository is public. The project must not depend on the owner's own setup. Whoever can replace the agent's image has root on the server, so who can publish one matters.

## Decision
GitHub Actions builds both images and publishes them to GitHub's registry, as `ghcr.io/samred-adebayo/logs-aggregator-hub` and `-agent`. The server only downloads them.

- **When:** only when a tag such as `v0.1.0` is pushed, on a commit of `main`. A merge publishes nothing. There is no `latest` tag.
- **Who may:** one job in `.github/workflows/release.yml`, with the token that GitHub makes for that run. No other workflow may write packages, and no password is stored.
- **One version for both:** the two images of a tag belong together, and one setting in `.env` picks both.
- **What is in them:** one Go program each, on Google's "distroless static" base, which has no shell and no package manager. The page is inside the hub's program (ADR 0031). Base images are pinned by digest, and actions by commit.
- **Processors:** Intel/AMD and ARM, compiled on one machine, because Go can compile for either.
- **Users:** the hub runs as user 65532, which has no rights on the server. The agent runs as root, which its access to the Docker socket amounts to anyway.
- **The guide is tested:** CI runs the commands of `docs/DEPLOY.md` as they are written there.

## Alternatives considered
- **Building on the server:** no registry and nothing published. But compiling takes memory and disk that the apps need, the server needs the source, and going back to an old version means building it again.
- **Docker Hub:** the best known registry. But it needs a second account and a stored password, and limits downloads without a login.
- **Publishing every merge:** always up to date. But then a merge would be a release, and the owner wants to choose.
- **Alpine or Debian as the base:** has a shell to look around with. But it brings packages to keep updated, and a shell is of use to an attacker too.

## Consequences
- Easier: an update is one changed line and two commands, and going back is the same. The server never compiles anything.
- Harder: there is no shell in the containers, so looking inside goes through the programs' own commands. New base images arrive only when someone changes the digests.
- We live with: GitHub can't be down when the server downloads an image. The first release makes the packages private, and the owner makes them public once, by hand. Whoever can push a tag to the repository can publish an image. A tag can be moved to another image later; only a digest can't.

## Revisit when
- The repository becomes private, or moves away from GitHub.
- Someone other than the owner can push tags.
- Releases come out more than once a month, so that choosing each one is a chore.
