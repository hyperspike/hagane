#!/usr/bin/env bash
# Builds and publishes a release.
# shellcheck disable=SC2034
set -euo pipefail
DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(git rev-parse --show-toplevel)"
source "$DIR/lib.sh"
. ./common.sh
export VERSION="${1:-dev}"

# Builds the image for a tag.
build_image() {
  local tag=$1
  docker build -f deploy/Dockerfile -t "app:$tag" .
  log "built $GITHUB_SHA by $user"
}

function main {
  build_image "$VERSION"
  "$ROOT/hack/gen.sh" --all
  bash ./tools/check.sh
  APP_MODE=release go run ./cmd/app
  shared_helper
  IFS= read -r line < /dev/null || true
  # NOTE: tokens come from CI.
  if [[ -n "${PUBLISH_TOKEN:-}" ]]; then publish; fi
}
user=me
main "$@"
