#!/usr/bin/env bash
# make notices / make check-notices (docs/design/shipping.md, §1).
#   1. go-licenses over what ships (./cmd/hagane), with docs/licence-overrides.csv
#      for the modules it misreads: no forbidden or restricted (GPL, LGPL, AGPL,
#      SSPL, BUSL, ...) or unknown licence.
#   2. The licence of every module and npm package that ships is recorded in
#      docs/licences.csv; a change fails until it is reviewed and regenerated
#      (UPDATE=1 make notices).
#   3. internal/notices/THIRD_PARTY_NOTICES.txt: their licence and notice texts,
#      embedded in the binary (hagane notices, /licences.txt).
set -euo pipefail
cd "$(dirname "$0")/.."
record=docs/licences.csv
notices=internal/notices/THIRD_PARTY_NOTICES.txt
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export GOWORK=off
go build -modfile=tools/go.mod -o "$work/go-licenses" github.com/google/go-licenses/v2
lic=(env GOOS=linux GOARCH=amd64 CGO_ENABLED=0 "$work/go-licenses")
quiet() { grep -v -e '^W' -e '^E.*no license found' -e '^/.*\.[a-zA-Z]*$' >&2 || true; }

"${lic[@]}" report ./cmd/hagane --ignore github.com/hyperspike/hagane 2> >(quiet) >"$work/go.csv"
node scripts/notices.mjs "$work" docs/licence-overrides.csv "$work/record.csv" "$work/notices.txt"

if [ "${UPDATE:-}" = 1 ]; then
	cp "$work/record.csv" "$record"
	cp "$work/notices.txt" "$notices"
	echo "wrote $record and $notices"
	exit 0
fi
status=0
diff -u "$record" "$work/record.csv" || status=1
cmp -s "$notices" "$work/notices.txt" || { echo "$notices is out of date" >&2; status=1; }
if [ $status != 0 ]; then
	echo "licences changed: review the diff, then UPDATE=1 make notices" >&2
	exit 1
fi
echo "notices: clean ($(($(wc -l <"$record") - 1)) recorded)"
