# PostgreSQL 18 with pgvector and pgGraph (CREATE EXTENSION graph).
#
# pgGraph (https://github.com/evokoa/pggraph, Apache-2.0) ships no Linux
# packages, so it is built here with pgrx and copied into the pgvector image.
# Both stages are Debian bookworm, so the extension links against the same
# glibc as the runtime. The builder recipe follows pgGraph's own Dockerfile.
#
# Build: docker build -t codeboard-postgres:18 deploy/postgres

ARG RUST_IMAGE=docker.io/library/rust:1.96.0-bookworm@sha256:5e2214abe154fe26e39f64488952e5c991eeed1d6d6da7cc8381ae83927f0cfc
ARG POSTGRES_IMAGE=docker.io/pgvector/pgvector:0.8.7-pg18@sha256:38681dc6eaf55308e2a4c6de392d131652dcfac70e1263e35cd9b5ea3fe39782

# checkov:skip=CKV_DOCKER_7: the image ARGs above pin tags and digests
FROM ${RUST_IMAGE} AS builder

ARG PG_MAJOR=18
ARG PGRX_VERSION=0.19.1
ARG PGGRAPH_VERSION=1.2.1
# Commit of the v${PGGRAPH_VERSION} tag; the build fails if the tag moves.
ARG PGGRAPH_COMMIT=1bbe30149100b49fc4a1494bd3afbeba82070092

SHELL ["/bin/bash", "-o", "pipefail", "-c"]

RUN apt-get -o Acquire::Retries=3 update \
    && apt-get -o Acquire::Retries=3 install -y --no-install-recommends \
        ca-certificates curl gnupg lsb-release \
    && curl -fsSL https://www.postgresql.org/media/keys/ACCC4CF8.asc \
        | gpg --dearmor -o /usr/share/keyrings/postgresql.gpg \
    && echo "deb [signed-by=/usr/share/keyrings/postgresql.gpg] http://apt.postgresql.org/pub/repos/apt $(lsb_release -cs)-pgdg main" \
        > /etc/apt/sources.list.d/pgdg.list \
    && apt-get -o Acquire::Retries=3 update \
    && apt-get -o Acquire::Retries=3 install -y --no-install-recommends \
        postgresql-${PG_MAJOR} postgresql-server-dev-${PG_MAJOR} \
    && rm -rf /var/lib/apt/lists/*

RUN --mount=type=cache,target=/usr/local/cargo/registry \
    cargo install cargo-pgrx --version "${PGRX_VERSION}" --locked

RUN git clone --depth 1 --branch "v${PGGRAPH_VERSION}" https://github.com/evokoa/pggraph.git /src/pggraph \
    && test "$(git -C /src/pggraph rev-parse HEAD)" = "${PGGRAPH_COMMIT}"

WORKDIR /src/pggraph/graph
RUN --mount=type=cache,target=/usr/local/cargo/registry \
    cargo pgrx init --pg${PG_MAJOR}=/usr/lib/postgresql/${PG_MAJOR}/bin/pg_config \
    && cargo pgrx package --pg-config=/usr/lib/postgresql/${PG_MAJOR}/bin/pg_config

FROM ${POSTGRES_IMAGE}

ARG PG_MAJOR=18
ARG PGGRAPH_VERSION=1.2.1

LABEL org.opencontainers.image.description="PostgreSQL ${PG_MAJOR} with pgvector and pgGraph ${PGGRAPH_VERSION} for Codeboard" \
      org.opencontainers.image.licenses="PostgreSQL AND Apache-2.0"

COPY --from=builder /src/pggraph/graph/target/release/graph-pg${PG_MAJOR}/usr/share/postgresql/${PG_MAJOR}/extension/graph* /usr/share/postgresql/${PG_MAJOR}/extension/
COPY --from=builder /src/pggraph/graph/target/release/graph-pg${PG_MAJOR}/usr/lib/postgresql/${PG_MAJOR}/lib/graph.so /usr/lib/postgresql/${PG_MAJOR}/lib/
COPY --from=builder /src/pggraph/LICENSE /usr/share/doc/pggraph/LICENSE
COPY --from=builder /src/pggraph/NOTICE /usr/share/doc/pggraph/NOTICE

# Preloading is optional for pgGraph but registers its GUCs at startup and
# pre-warms persisted graph artifacts. There is no pg_cron: Codeboard's worker
# drives pgGraph maintenance.
CMD ["postgres", "-c", "shared_preload_libraries=graph"]
