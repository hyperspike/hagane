#!/usr/bin/env bash
# docker compose for this stack with the settings setup.sh generated:
#   ./compose.sh ps | logs -f app | down | up -d --wait
set -euo pipefail
cd "$(dirname "$0")"
exec docker compose --env-file "${CODEBOARD_LAN_STATE:-.local}/env" "$@"
