# syntax=docker/dockerfile:1
# The demo stack's one image (docker-compose.yml): hagane, gitdb's node,
# router, admin and CLI, and forgejo-runner, with git, psql, curl and jq
# for the setup steps. For testing and demos only, never production: every
# service runs as root and the stack's keys are development keys.
#
# The build context is this repo; gitdb comes from the named context
# "gitdb" (../gitdb), as go.mod's replace directives expect beside it.
# Only the parts the Go builds need are copied, path by path, so BuildKit
# sends only those: the rest of either checkout (git history, worktrees,
# binaries, the spike's Rust build output) can be gigabytes. For this repo,
# Dockerfile.dockerignore is an allowlist as well.

FROM node:26-alpine AS web
WORKDIR /src
COPY package.json package-lock.json .npmrc ./
RUN --mount=type=cache,target=/root/.npm npm ci --ignore-scripts
COPY web web
# The SPA's messages are the catalogue Go shares (web/src/lib/i18n.ts).
COPY internal/i18n/messages internal/i18n/messages
RUN node_modules/.bin/vite build --config web/vite.config.ts

FROM golang:1.27.5-alpine AS build
WORKDIR /src/hagane
COPY --from=gitdb go.mod go.sum /src/gitdb/
COPY --from=gitdb api /src/gitdb/api
COPY --from=gitdb cmd /src/gitdb/cmd
COPY --from=gitdb internal /src/gitdb/internal
COPY --from=gitdb gitdbtest /src/gitdb/gitdbtest
COPY go.mod go.sum ./
COPY third_party third_party
# The client module (go.mod replaces it with ./client): its go.mod for
# the download, its code with the rest.
COPY client/go.mod client/go.sum client/
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd cmd
COPY internal internal
COPY client client
COPY mcp mcp
COPY web web
COPY --from=web /src/web/dist web/dist
# Stripped (-s -w): no symbol table or DWARF, about a quarter of each
# binary. Panics still print their stack traces.
ENV CGO_ENABLED=0
# The release, and the oldest it upgrades from (internal/version); a build
# without them is "dev", which upgrades from anything.
ARG HAGANE_RELEASE=dev
ARG HAGANE_UPGRADES_FROM=
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
	go build -trimpath -ldflags="-s -w -X github.com/hyperspike/hagane/internal/version.Release=${HAGANE_RELEASE} -X github.com/hyperspike/hagane/internal/version.UpgradesFrom=${HAGANE_UPGRADES_FROM}" -o /out/ ./cmd/hagane
# A layer of its own, so a change to Hagane doesn't rebuild gitdb.
# hadolint ignore=DL3059
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
	go -C /src/gitdb build -trimpath -ldflags='-s -w' -o /out/ ./cmd/gitdb ./cmd/gitdb-node ./cmd/gitdb-router ./cmd/gitdb-admin
# The stock runner the Actions tests use (Makefile FORGEJO_RUNNER_VERSION).
ARG FORGEJO_RUNNER_VERSION=v13.3.0
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
	GOBIN=/out go install -trimpath -ldflags='-s -w' code.forgejo.org/forgejo/runner/v13@${FORGEJO_RUNNER_VERSION} \
	&& mv /out/runner /out/forgejo-runner

FROM alpine:3.25
RUN apk add --no-cache ca-certificates 'git>=2.45' postgresql17-client curl jq openssl
COPY --from=build /out/ /usr/local/bin/
COPY LICENSE NOTICE internal/notices/THIRD_PARTY_NOTICES.txt /usr/share/doc/hagane/
COPY deploy/compose/setup.sh deploy/compose/seed.sh /usr/local/bin/
WORKDIR /state
