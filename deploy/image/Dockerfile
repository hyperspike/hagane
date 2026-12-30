# syntax=docker/dockerfile:1
# Hagane's release image, ghcr.io/hyperspike/hagane:<release>: the hagane
# binary alone (serve, registry and every one-shot command), static
# (CGO_ENABLED=0), on distroless as uid 65532, for linux/amd64 and
# linux/arm64. forge-operator runs it (its docs/design/hagane.md); compose's
# demo image (deploy/compose) is the one with gitdb, psql and a runner.
#
#   make image                          # this machine's platform
#   make image PLATFORMS=linux/amd64,linux/arm64 IMAGE=ghcr.io/hyperspike/hagane:0.42.0 PUSH=1
#
# The build context is this repo; gitdb comes from the named context
# "gitdb" (../gitdb), as go.mod's replace directives expect beside it.

ARG NODE_IMAGE=node:24-alpine
ARG GO_IMAGE=golang:1.27.5-alpine
ARG BASE_IMAGE=gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab

# The SPA and the Go build run on the builder's platform; Go cross-compiles.
FROM --platform=$BUILDPLATFORM ${NODE_IMAGE} AS web
WORKDIR /src
COPY package.json package-lock.json .npmrc ./
RUN --mount=type=cache,target=/root/.npm npm ci --ignore-scripts
COPY web web
# The SPA's messages are the catalogue Go shares (web/src/lib/i18n.ts).
COPY internal/i18n/messages internal/i18n/messages
RUN node_modules/.bin/vite build --config web/vite.config.ts

FROM --platform=$BUILDPLATFORM ${GO_IMAGE} AS build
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
ARG TARGETOS
ARG TARGETARCH
# The release and the oldest it upgrades from (internal/version): the
# upgrade check refuses a path the release doesn't support.
ARG HAGANE_RELEASE=dev
ARG HAGANE_UPGRADES_FROM=
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
	CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath \
	-ldflags="-s -w -X github.com/hyperspike/hagane/internal/version.Release=${HAGANE_RELEASE} -X github.com/hyperspike/hagane/internal/version.UpgradesFrom=${HAGANE_UPGRADES_FROM}" \
	-o /out/hagane ./cmd/hagane

FROM ${BASE_IMAGE}
ARG HAGANE_RELEASE=dev
LABEL org.opencontainers.image.title="hagane" \
      org.opencontainers.image.version="${HAGANE_RELEASE}" \
      org.opencontainers.image.source="https://github.com/hyperspike/hagane" \
      org.opencontainers.image.licenses="LicenseRef-Hyperspike-Proprietary"
COPY --from=build /out/hagane /usr/local/bin/hagane
COPY LICENSE internal/notices/THIRD_PARTY_NOTICES.txt /usr/share/doc/hagane/
# serve on HAGANE_ADDR, its operations listener on HAGANE_METRICS_LISTEN.
ENV HAGANE_ADDR=:8080 HAGANE_METRICS_LISTEN=:9090
EXPOSE 8080 9090
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/hagane"]
CMD ["serve"]
