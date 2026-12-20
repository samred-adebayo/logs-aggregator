# Builds the two images: `docker build --target hub .` and `docker build --target agent .`.
# `docs/DEPLOY.md` runs the published ones, which .github/workflows/release.yml makes.
# Both base images are pinned by digest, so the same commit gives the same base.

# The compiler runs on the machine that builds, and compiles for the one that will run.
FROM --platform=$BUILDPLATFORM golang:1.27.5-trixie@sha256:9e90ede802d84ae4c908cea5ebd9751386bd5c925d94e51c45b38844341e4e50 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
# .dockerignore lets in only what the two programs are compiled from.
COPY . .
ARG TARGETOS TARGETARCH
# What `-version` prints. The release sets it to the tag.
ARG VERSION=dev
RUN mkdir -p /out/data && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
    -ldflags "-s -w -X github.com/samred-adebayo/logs-aggregator/internal/version.Version=$VERSION" \
    -o /out/ ./cmd/hub ./cmd/agent

# "distroless static": CA certificates, time zones and a user list. No shell, no package manager.
FROM gcr.io/distroless/static-debian13@sha256:4c2cd1dee442c9a99924a378c7c126fac8fef14771579ef567c3f2bdd7a5122a AS base
LABEL org.opencontainers.image.source=https://github.com/samred-adebayo/logs-aggregator

# The agent stays root: the Docker socket belongs to root, and is root anyway (ADR 0017).
FROM base AS agent
COPY --from=build /out/agent /usr/local/bin/agent
COPY --from=build --chmod=700 /out/data /data
WORKDIR /data
ENTRYPOINT ["agent"]

# The hub is an ordinary user, "nonroot" in distroless. A new volume takes the owner and the
# mode of the folder it is mounted on, so this user can write to /data and no other can read it.
FROM base AS hub
COPY --from=build /out/hub /usr/local/bin/hub
COPY --from=build --chown=65532:65532 --chmod=700 /out/data /data
WORKDIR /data
USER 65532:65532
ENTRYPOINT ["hub"]
