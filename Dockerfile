# syntax=docker/dockerfile:1
# One image for every component: `serve`, `worker`, `mirror worker`,
# `migrate` and the operator CLI are subcommands of one static binary.
#
# Base images are pinned by digest. To update, resolve the new digest and
# replace both the tag comment and the digest (docs/operations/deploy.md):
#   docker buildx imagetools inspect golang:1.27.3-bookworm --format '{{json .Manifest.Digest}}'
#   docker buildx imagetools inspect node:26-bookworm-slim --format '{{json .Manifest.Digest}}'
#   docker buildx imagetools inspect gcr.io/distroless/static-debian12:nonroot --format '{{json .Manifest.Digest}}'

# The portal web UI (web/), built once for every platform: the output is
# static files. npm runs no install scripts.
# node:26-bookworm-slim
FROM --platform=$BUILDPLATFORM node@sha256:0042e17d232a87a2cd485be1da7900fca4d10a4ad11b29e9285da1d2e54798c9 AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci --ignore-scripts
COPY api ../api
COPY web ./
RUN npm run build && npm run check:dist

# golang:1.27.3-bookworm
FROM --platform=$BUILDPLATFORM golang@sha256:972b4110ba0f47539a975c31e52c64765e1ff19f2d74469ae4a595c6676e80a5 AS build
ARG TARGETOS TARGETARCH
ARG VERSION=0.0.0-dev
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY migrations ./migrations
COPY --from=web /src/internal/webui/dist ./internal/webui/dist
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -buildvcs=false -tags webui \
      -ldflags "-s -w -X vouchersecurity.com/codeboard/internal/version.Version=${VERSION}" \
      -o /out/codeboard ./cmd/codeboard

# gcr.io/distroless/static-debian12:nonroot (no shell, no package manager,
# no git: the mirror uses go-git in process)
FROM gcr.io/distroless/static-debian12@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
ARG VERSION=0.0.0-dev
LABEL org.opencontainers.image.title="codeboard" \
      org.opencontainers.image.description="Self-hosted, permission-aware shared memory for AI coding agents, served over MCP" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.source="https://vouchersecurity.com/codeboard" \
      org.opencontainers.image.version="${VERSION}"
COPY --from=build /out/codeboard /codeboard
USER 65532:65532
ENV CODEBOARD_LISTEN=:8080 \
    CODEBOARD_METRICS_LISTEN=:9090 \
    CODEBOARD_MIRROR_CACHE_DIR=/tmp/mirror
EXPOSE 8080 9090
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 CMD ["/codeboard", "healthcheck"]
ENTRYPOINT ["/codeboard"]
CMD ["serve"]
