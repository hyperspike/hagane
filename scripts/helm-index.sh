#!/usr/bin/env bash
# make helm-index: the Helm repository GitHub Pages serves, written into OUT_DIR: an index.yaml
# of the Hagane chart every release carries, whose URLs point at the release assets, KEYS (the
# public key the charts are signed with; each chart's .prov is a release asset beside it), and
# a page saying how to add the repository. It is rebuilt from all the releases each time, so it
# keeps no state of its own and picks up releases from before it existed. As in
# forge-operator and valkey-operator.
#
#   scripts/helm-index.sh OUT_DIR PAGES_URL
#
# Needs gh (GH_TOKEN in CI) and helm.
set -euo pipefail
cd "$(dirname "$0")/.."

out=$1
pages_url=$2
repo=${GITHUB_REPOSITORY:-hyperspike/hagane}

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$out"
rm -f "$out/index.yaml"

# Each published release and the chart it carries (helm sorts the index by version).
gh api "repos/$repo/releases" --paginate \
	--jq '.[] | select(.draft | not) | .tag_name as $t | .assets[]
		| select(.name | test("^hagane-.*\\.tgz$")) | "\($t) \(.name)"' >"$work/assets"

while read -r tag asset; do
	dir="$work/charts/$tag"
	mkdir -p "$dir"
	gh release download "$tag" -R "$repo" -p "$asset" -D "$dir"
	merge=()
	[ -f "$out/index.yaml" ] && merge=(--merge "$out/index.yaml")
	helm repo index "$dir" --url "https://github.com/$repo/releases/download/$tag" ${merge[@]+"${merge[@]}"}
	mv "$dir/index.yaml" "$out/index.yaml"
done <"$work/assets"

[ -f "$out/index.yaml" ] || { echo "no release carries a hagane chart" >&2 && exit 1; }
echo "indexed $(wc -l <"$work/assets" | tr -d ' ') charts"
cp KEYS "$out/KEYS"

cat >"$out/index.html" <<HTML
<!doctype html>
<html lang="en">
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Hagane Helm repository</title>
<style>body{font:16px/1.5 system-ui,sans-serif;max-width:42rem;margin:3rem auto;padding:0 1rem}pre{background:#f4f4f5;padding:1rem;overflow-x:auto}</style>
<h1>Hagane Helm repository</h1>
<p>The Helm chart of <a href="https://github.com/$repo">Hagane</a>, the forge.</p>
<pre>helm repo add hagane $pages_url
helm install hagane hagane/hagane --namespace hagane --create-namespace -f values.yaml</pre>
<p>Charts are signed: check one with
<code>helm pull hagane/hagane --verify --keyring hyperspike.gpg</code>, where
<code>hyperspike.gpg</code> is <a href="KEYS">KEYS</a> run through <code>gpg --dearmor</code>.</p>
<p>The chart is also published to <code>oci://ghcr.io/hyperspike/charts/hagane</code>.
See the <a href="https://docs.hyperspike.io/hagane/">installation guide</a>.</p>
</html>
HTML
