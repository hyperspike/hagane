# PostgreSQL 18 + pgvector with pgBackRest, for the restore drill and as a
# reference for adding pgBackRest to a self-managed PostgreSQL host.
# pgvector/pgvector:0.8.7-pg18 (Debian, PGDG apt repository preconfigured)
FROM pgvector/pgvector:0.8.7-pg18@sha256:38681dc6eaf55308e2a4c6de392d131652dcfac70e1263e35cd9b5ea3fe39782
RUN apt-get update \
 && apt-get install -y --no-install-recommends pgbackrest \
 && rm -rf /var/lib/apt/lists/* \
 && install -d -o postgres -g postgres -m 750 /var/lib/pgbackrest /var/log/pgbackrest /var/spool/pgbackrest
COPY pgbackrest.conf /etc/pgbackrest/pgbackrest.conf
