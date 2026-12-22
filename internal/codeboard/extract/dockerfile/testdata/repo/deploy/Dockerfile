# syntax=docker/dockerfile:1

# Builds the binary.
FROM golang:1.25 AS builder
WORKDIR /src
COPY go.mod go.sum ./
COPY cmd/ ./cmd/
COPY scripts/prep.sh /usr/local/bin/
RUN --mount=type=cache,target=/root/.cache go build -o /out/app ./cmd/app
RUN ./scripts/prep.sh

FROM builder AS test
RUN go test ./...

FROM gcr.io/distroless/static
COPY --from=builder /out/app /app
COPY --from=nginx:latest /etc/nginx/nginx.conf /etc/
ENV APP_MODE=prod LOG_LEVEL=info
ENTRYPOINT ["/app"]
