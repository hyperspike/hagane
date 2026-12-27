#!/usr/bin/env bash
# make airgap-bundle (docs/design/shipping.md, decision 23): everything an
# air-gapped cell needs, in one directory to carry inside:
#   images.tar          every image in deploy/airgap/images.txt (docker save)
#   images.digests      each image's id, to check after loading
#   advisories/         OSV's archives (hagane graph advisories fetch)
#   LICENSE, THIRD_PARTY_NOTICES.txt
#   SHA256SUMS
# Run on a connected machine with Docker. OUT names the directory
# (default dist/airgap-<date>); GITDB is gitdb's checkout (default ../gitdb).
set -euo pipefail
cd "$(dirname "$0")/.."
out=${OUT:-dist/airgap-$(date -u +%Y%m%d)}
mkdir -p "$out/advisories"
images=()
while read -r i; do images+=("$i"); done < <(sed -e 's/#.*//' deploy/airgap/images.txt | awk 'NF {print $1}')

if ! docker image inspect hagane-demo:dev >/dev/null 2>&1 || [ "${REBUILD:-}" = 1 ]; then
	docker build -f deploy/compose/Dockerfile --build-context gitdb="${GITDB:-../gitdb}" -t hagane-demo:dev .
fi
if ! docker image inspect hagane-graph-postgres:18 >/dev/null 2>&1; then
	docker build -t hagane-graph-postgres:18 deploy/graph-postgres
fi
: >"$out/images.digests"
for i in "${images[@]}"; do
	docker image inspect "$i" >/dev/null 2>&1 || docker pull "$i"
	echo "$i $(docker image inspect --format '{{.Id}}' "$i")" >>"$out/images.digests"
done
docker save -o "$out/images.tar" "${images[@]}"

GOWORK=off go run ./cmd/hagane graph advisories fetch --out "$out/advisories"
cp LICENSE "$out/"
cp internal/notices/THIRD_PARTY_NOTICES.txt "$out/"
(cd "$out" && find . -type f ! -name SHA256SUMS | sort | xargs shasum -a 256 >SHA256SUMS)
echo "wrote $out"
