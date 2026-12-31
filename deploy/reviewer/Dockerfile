# syntax=docker/dockerfile:1
# Hagane's reviewer (docs/design/reviewer-agent.md): an image for agent
# runners, with hagane-reviewer on PATH and a shell for the workflow's run
# step. Use it as an agent runner's job image (forge-operator's
# agent:kubernetes://<image> label), or COPY the binary into your own.
#
# hagane-reviewer notices prints the licences and notices of the Go modules
# it links (make notices); the image also carries them, with Hagane's
# LICENSE and NOTICE, in /usr/share/doc/hagane-reviewer/. The image's Alpine packages
# (ca-certificates, git and what they need) are Alpine's, under their own
# licences (apk info --license <package> names them).
#
# The build context is this repo, with gitdb as the named context "gitdb"
# (../gitdb), as go.mod's replace directives expect:
#   docker build --build-context gitdb=../gitdb -f deploy/reviewer/Dockerfile .

FROM golang:1.27.5-alpine AS build
WORKDIR /src/hagane
COPY --from=gitdb go.mod go.sum /src/gitdb/
COPY --from=gitdb api /src/gitdb/api
COPY --from=gitdb internal /src/gitdb/internal
COPY go.mod go.sum ./
COPY third_party third_party
COPY client/go.mod client/go.sum client/
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY client client
COPY internal internal
COPY cmd/hagane-reviewer cmd/hagane-reviewer
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -o /out/hagane-reviewer ./cmd/hagane-reviewer

FROM alpine:3.25
# apk upgrade takes the distribution's security fixes on each build: the
# release's Trivy scan fails on a fixed HIGH or CRITICAL left in the base.
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates git && adduser -D -u 10001 reviewer
COPY --from=build /out/hagane-reviewer /usr/local/bin/hagane-reviewer
COPY LICENSE NOTICE cmd/hagane-reviewer/THIRD_PARTY_NOTICES.txt /usr/share/doc/hagane-reviewer/
USER 10001:10001
ENTRYPOINT []
