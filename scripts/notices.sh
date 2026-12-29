#!/usr/bin/env bash
# make notices / make check-notices (docs/design/shipping.md, §1), for each
# binary that ships on its own:
#   - ./cmd/hagane, with the SPA's npm packages: docs/licences.csv and
#     internal/notices/THIRD_PARTY_NOTICES.txt (hagane notices, /licences.txt);
#   - ./cmd/hagane-reviewer, the reviewer agent's image
#     (docs/design/reviewer-agent.md): docs/licences-reviewer.csv and
#     cmd/hagane-reviewer/THIRD_PARTY_NOTICES.txt (hagane-reviewer notices,
#     and /usr/share/doc/hagane-reviewer/ in its image);
#   - ./cmd/hagsd, the CLI hags and its daemon (make cli-dist; hags links a
#     subset of hagsd): docs/licences-hags.csv and
#     packaging/THIRD_PARTY_NOTICES-hags.txt (in the archives and packages).
# ONLY=<name> does one of them (hagane's needs npm ci; the others don't).
# For each:
#   1. go-licenses over what ships, with docs/licence-overrides.csv for the
#      modules it misreads: no forbidden or restricted (GPL, LGPL, AGPL, SSPL,
#      BUSL, ...) or unknown licence.
#   2. The licence of every module (and npm package) that ships is recorded;
#      a change fails until it is reviewed and regenerated
#      (UPDATE=1 make notices).
#   3. The notices: their licence and notice texts, embedded in the binary.
set -euo pipefail
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export GOWORK=off
go build -modfile=tools/go.mod -o "$work/go-licenses" github.com/google/go-licenses/v2
lic=(env GOOS=linux GOARCH=amd64 CGO_ENABLED=0 "$work/go-licenses")
quiet() { grep -v -e '^W' -e '^E.*no license found' -e '^/.*\.[a-zA-Z]*$' >&2 || true; }

status=0
# notices NAME PKG RECORD NOTICES NPM TITLE
notices() {
	local name=$1 pkg=$2 record=$3 out=$4 npm=$5 title=$6 dir="$work/$1"
	if [ -n "${ONLY:-}" ] && [ "$ONLY" != "$name" ]; then return; fi
	mkdir -p "$dir"
	"${lic[@]}" report "$pkg" --ignore github.com/hyperspike/hagane 2> >(quiet) >"$dir/go.csv"
	NOTICES_PKG=$pkg NOTICES_NPM=$npm NOTICES_TITLE=$title NOTICES_RECORD=$record \
		node scripts/notices.mjs "$dir" docs/licence-overrides.csv "$dir/record.csv" "$dir/notices.txt"
	if [ "${UPDATE:-}" = 1 ]; then
		cp "$dir/record.csv" "$record"
		cp "$dir/notices.txt" "$out"
		echo "$name: wrote $record and $out"
		return
	fi
	local bad=0
	diff -u "$record" "$dir/record.csv" || bad=1
	cmp -s "$out" "$dir/notices.txt" || { echo "$out is out of date" >&2; bad=1; }
	if [ $bad != 0 ]; then
		status=1
		return
	fi
	echo "$name notices: clean ($(($(wc -l <"$record") - 1)) recorded)"
}

notices hagane ./cmd/hagane docs/licences.csv internal/notices/THIRD_PARTY_NOTICES.txt 1 "Hagane"
notices hagane-reviewer ./cmd/hagane-reviewer docs/licences-reviewer.csv cmd/hagane-reviewer/THIRD_PARTY_NOTICES.txt 0 \
	"Hagane's reviewer (hagane-reviewer)"
notices hags ./cmd/hagsd docs/licences-hags.csv packaging/THIRD_PARTY_NOTICES-hags.txt 0 \
	"Hagane's CLI (hags and hagsd)"
if [ $status != 0 ]; then
	echo "licences changed: review the diff, then UPDATE=1 make notices" >&2
	exit 1
fi
