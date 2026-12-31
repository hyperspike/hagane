#!/usr/bin/env bash
# make cli-dist: the CLI, hags and its daemon hagsd, built to install
# (docs/guides/hags.md, "Installing"). Into dist/cli/$CLI_VERSION/:
#   - hags_<v>_<os>_<arch>.tar.gz for linux and darwin, amd64 and arm64,
#     each with both binaries (hags finds hagsd next to itself), LICENSE,
#     Codeboard's LICENSE and NOTICE, and the third-party notices;
#   - hags_<v>_<arch>.deb and hags-<v>-1.<arch>.rpm for linux (nfpm,
#     packaging/nfpm.yaml), installing /usr/bin/hags and /usr/bin/hagsd;
#   - hags.rb, the Homebrew formula (packaging/homebrew/hags.rb.tmpl), its
#     URLs under $CLI_DOWNLOAD_URL, by default $CLI_DIST_URL/<v>/;
#   - SHA256SUMS of all of them.
# Nothing is published: copy the directory to $CLI_DIST_URL/<v>/ for that.
set -euo pipefail
cd "$(dirname "$0")/.."
: "${CLI_VERSION:?}" "${CLI_DIST_URL:?}" "${CLI_MAINTAINER:?}"
export GOWORK=off
v=$CLI_VERSION
out=dist/cli/$v
rm -rf "$out"
mkdir -p "$out"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# The version hags and hagsd report (and send as their User-Agent) is
# Codeboard's; internal/version's Release is set too, for anything that
# reports Hagane's.
ldflags="-s -w -X github.com/hyperspike/hagane/internal/codeboard/version.Version=$v -X github.com/hyperspike/hagane/internal/version.Release=$v"
root=$PWD
go build -modfile=tools/go.mod -o "$work/nfpm" github.com/goreleaser/nfpm/v2/cmd/nfpm
nfpm=("$work/nfpm")
# The archives' files are root's, as the packages' are, not the builder's.
if tar --version 2>/dev/null | grep -q bsdtar; then
	owner=(--uid 0 --gid 0 --uname root --gname root)
else
	owner=(--owner=0 --group=0 --numeric-owner)
fi

for platform in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64; do
	os=${platform%/*} arch=${platform#*/}
	name=hags_${v}_${os}_${arch}
	stage=$work/$name
	mkdir -p "$stage"
	for cmd in hags hagsd; do
		CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags="$ldflags" -o "$stage/$cmd" "./cmd/$cmd"
	done
	cp LICENSE "$stage/LICENSE"
	cp NOTICE "$stage/NOTICE"
	cp internal/codeboard/LICENSE "$stage/LICENSE.codeboard"
	cp internal/codeboard/NOTICE "$stage/NOTICE.codeboard"
	cp packaging/THIRD_PARTY_NOTICES-hags.txt "$stage/THIRD_PARTY_NOTICES.txt"
	# COPYFILE_DISABLE keeps macOS's tar from adding ._ files.
	COPYFILE_DISABLE=1 tar "${owner[@]}" -C "$work" -czf "$out/$name.tar.gz" "$name"
	if [ "$os" = linux ]; then
		for packager in deb rpm; do
			(cd "$stage" && CLI_ARCH=$arch CLI_VERSION=$v CLI_DIST_URL=$CLI_DIST_URL CLI_MAINTAINER=$CLI_MAINTAINER \
				"${nfpm[@]}" package --config "$root/packaging/nfpm.yaml" --packager "$packager" --target "$root/$out/" >/dev/null)
		done
	fi
done

sum() { shasum -a 256 "$out/$1" | cut -d' ' -f1; }
sed -e "s|@VERSION@|$v|g" -e "s|@URL@|${CLI_DOWNLOAD_URL:-$CLI_DIST_URL/$v}|g" -e "s|@HOMEPAGE@|$CLI_DIST_URL|g" \
	-e "s|@SHA256_DARWIN_ARM64@|$(sum "hags_${v}_darwin_arm64.tar.gz")|" \
	-e "s|@SHA256_DARWIN_AMD64@|$(sum "hags_${v}_darwin_amd64.tar.gz")|" \
	-e "s|@SHA256_LINUX_ARM64@|$(sum "hags_${v}_linux_arm64.tar.gz")|" \
	-e "s|@SHA256_LINUX_AMD64@|$(sum "hags_${v}_linux_amd64.tar.gz")|" \
	packaging/homebrew/hags.rb.tmpl >"$out/hags.rb"

(cd "$out" && shasum -a 256 -- *.tar.gz *.deb *.rpm hags.rb >SHA256SUMS)
ls -l "$out"
