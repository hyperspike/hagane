# PostgreSQL 18 with pgvector and pgGraph (CREATE EXTENSION graph).
#
# pgGraph (https://github.com/evokoa/pggraph, Apache-2.0) ships no Linux
# packages, so it is built here with pgrx and copied into the pgvector image.
# Both stages are Debian bookworm, so the extension links against the same
# glibc as the runtime. The builder recipe follows pgGraph's own Dockerfile.
#
# Build: docker build -t hagane-graph-postgres:18 deploy/graph-postgres
#
# The cnpg target is the same extensions on CloudNativePG's own image (its
# standard image already carries pgvector), for forge-operator's Clusters:
#   docker build --target cnpg -t hagane-postgres:18 deploy/graph-postgres
# CNPG runs postgres itself, so that target has no CMD: the operator puts the
# preload libraries and settings below in the Cluster's spec.postgresql.

ARG RUST_IMAGE=docker.io/library/rust:1.96.0-bookworm@sha256:5e2214abe154fe26e39f64488952e5c991eeed1d6d6da7cc8381ae83927f0cfc
ARG POSTGRES_IMAGE=docker.io/pgvector/pgvector:0.8.7-pg18@sha256:38681dc6eaf55308e2a4c6de392d131652dcfac70e1263e35cd9b5ea3fe39782
ARG CNPG_IMAGE=ghcr.io/cloudnative-pg/postgresql:18-standard-bookworm@sha256:eae88abddd945909bae3b056b1084cac76c6ac80595dd9a0eccc0f5942694e0c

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

# CloudNativePG's operand: uid 26, no CMD. Kept before the default stage so a
# plain build still gives the compose image.
FROM ${CNPG_IMAGE} AS cnpg

ARG PG_MAJOR=18
ARG PGGRAPH_VERSION=1.2.1
ARG HYPOPG_VERSION=1.4.6-1.pgdg12+1
ARG PG_QUALSTATS_VERSION=2.1.4-2.pgdg12+1
ARG PG_STAT_KCACHE_VERSION=2.3.2-2.pgdg12+1

LABEL org.opencontainers.image.description="PostgreSQL ${PG_MAJOR} for CloudNativePG with pgvector and pgGraph ${PGGRAPH_VERSION}, for Hagane" \
      org.opencontainers.image.licenses="PostgreSQL AND Apache-2.0"

USER root
COPY --from=builder /src/pggraph/graph/target/release/graph-pg${PG_MAJOR}/usr/share/postgresql/${PG_MAJOR}/extension/graph* /usr/share/postgresql/${PG_MAJOR}/extension/
COPY --from=builder /src/pggraph/graph/target/release/graph-pg${PG_MAJOR}/usr/lib/postgresql/${PG_MAJOR}/lib/graph.so /usr/lib/postgresql/${PG_MAJOR}/lib/
COPY --from=builder /src/pggraph/LICENSE /usr/share/doc/pggraph/LICENSE
COPY --from=builder /src/pggraph/NOTICE /usr/share/doc/pggraph/NOTICE
RUN apt-get -o Acquire::Retries=3 update \
    && apt-get -o Acquire::Retries=3 install -y --no-install-recommends \
        "postgresql-${PG_MAJOR}-hypopg=${HYPOPG_VERSION}" \
        "postgresql-${PG_MAJOR}-pg-qualstats=${PG_QUALSTATS_VERSION}" \
        "postgresql-${PG_MAJOR}-pg-stat-kcache=${PG_STAT_KCACHE_VERSION}" \
    && rm -rf /var/lib/apt/lists/*
USER 26

FROM ${POSTGRES_IMAGE}

ARG PG_MAJOR=18
ARG PGGRAPH_VERSION=1.2.1

LABEL org.opencontainers.image.description="PostgreSQL ${PG_MAJOR} with pgvector and pgGraph ${PGGRAPH_VERSION} for Codeboard" \
      org.opencontainers.image.licenses="PostgreSQL AND Apache-2.0"

COPY --from=builder /src/pggraph/graph/target/release/graph-pg${PG_MAJOR}/usr/share/postgresql/${PG_MAJOR}/extension/graph* /usr/share/postgresql/${PG_MAJOR}/extension/
COPY --from=builder /src/pggraph/graph/target/release/graph-pg${PG_MAJOR}/usr/lib/postgresql/${PG_MAJOR}/lib/graph.so /usr/lib/postgresql/${PG_MAJOR}/lib/
COPY --from=builder /src/pggraph/LICENSE /usr/share/doc/pggraph/LICENSE
COPY --from=builder /src/pggraph/NOTICE /usr/share/doc/pggraph/NOTICE

# Statement measurement (docs/decisions/code-lookups.md, phase 0), from PGDG,
# whose repository the base image already carries: pg_stat_kcache (CPU and
# real disk reads per statement), pg_qualstats (which predicates run, and
# index advice) and hypopg (hypothetical indexes, to check that advice as
# codeboard_app under RLS). pg_stat_statements and auto_explain ship with
# PostgreSQL. All are optional: Codeboard runs without them.
ARG HYPOPG_VERSION=1.4.5-2.pgdg12+1
ARG PG_QUALSTATS_VERSION=2.1.4-2.pgdg12+1
ARG PG_STAT_KCACHE_VERSION=2.3.2-2.pgdg12+1
RUN apt-get -o Acquire::Retries=3 update \
    && apt-get -o Acquire::Retries=3 install -y --no-install-recommends \
        "postgresql-${PG_MAJOR}-hypopg=${HYPOPG_VERSION}" \
        "postgresql-${PG_MAJOR}-pg-qualstats=${PG_QUALSTATS_VERSION}" \
        "postgresql-${PG_MAJOR}-pg-stat-kcache=${PG_STAT_KCACHE_VERSION}" \
    && rm -rf /var/lib/apt/lists/*

# Preloading is optional for pgGraph but registers its GUCs at startup and
# pre-warms persisted graph artifacts. There is no pg_cron: Codeboard's worker
# drives pgGraph maintenance.
#
# pg_qualstats samples 1 statement in 100 and keeps no constants: constants
# are search strings and grep patterns. auto_explain logs plans of statements
# slower than 250 ms, one in ten, with buffers but without per-node timing,
# and never their parameters (by default it logs them in full).
# deploy/lan/compose.yaml repeats this command with memory settings; keep the
# two in step.
CMD ["postgres", \
     "-c", "shared_preload_libraries=graph,pg_stat_statements,pg_stat_kcache,pg_qualstats,auto_explain", \
     "-c", "pg_qualstats.sample_rate=0.01", \
     "-c", "pg_qualstats.track_constants=off", \
     "-c", "auto_explain.log_min_duration=250ms", \
     "-c", "auto_explain.sample_rate=0.1", \
     "-c", "auto_explain.log_analyze=on", \
     "-c", "auto_explain.log_timing=off", \
     "-c", "auto_explain.log_buffers=on", \
     "-c", "auto_explain.log_parameter_max_length=0"]
