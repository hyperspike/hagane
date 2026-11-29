#!/bin/sh
# Rebuilds ../wasm/*.wasm: the tree-sitter runtime plus one grammar per
# module, compiled for wasm32 with no imports. Run through `make grammars`
# and commit the output; normal builds embed the committed modules and need
# no C toolchain.
#
# Needs: go (to fetch pinned sources from the module proxy, checked against
# the checksum database), clang and wasm-ld with the wasm32 target, patch,
# and the tree-sitter CLI with node (to regenerate the patched Python
# grammar).
set -eu

# Pinned sources. go-tree-sitter vendors the runtime's C sources.
RUNTIME=github.com/tree-sitter/go-tree-sitter@v0.25.0
PYTHON=github.com/tree-sitter/tree-sitter-python@v0.25.0
TYPESCRIPT=github.com/tree-sitter/tree-sitter-typescript@v0.23.2
RUST=github.com/tree-sitter/tree-sitter-rust@v0.24.2
HTML=github.com/tree-sitter/tree-sitter-html@v0.23.2
CSS=github.com/tree-sitter/tree-sitter-css@v0.25.0
# The community Swift grammar commits generated sources only on its
# with-generated-files branch; this is that branch at release 0.7.4.
SWIFT=github.com/alex-pinkus/tree-sitter-swift@v0.0.0-20261004031734-82bb3a533e08
C=github.com/tree-sitter/tree-sitter-c@v0.24.2
CPP=github.com/tree-sitter/tree-sitter-cpp@v0.23.4
BASH=github.com/tree-sitter/tree-sitter-bash@v0.25.1
JAVA=github.com/tree-sitter/tree-sitter-java@v0.23.5
CSHARP=github.com/tree-sitter/tree-sitter-c-sharp@v0.24.0
ZIG=github.com/tree-sitter-grammars/tree-sitter-zig@v1.1.2
LUA=github.com/tree-sitter-grammars/tree-sitter-lua@v0.5.0
# fwcd's main branch, tested against JetBrains' parser fixtures; no release
# has been tagged since 0.3.8 (2024). On 1,947 files of OkHttp,
# kotlinx.coroutines, ktor-samples and spring-petclinic-kotlin it parsed
# every file without an ERROR node, against 97-99% for
# tree-sitter-grammars' v1.1.0 (whose module is 3.5 MB to this one's 6.2).
KOTLIN=github.com/fwcd/tree-sitter-kotlin@v0.0.0-20261031170920-d6af96d2e23e

here=$(cd "$(dirname "$0")" && pwd)
out=$here/../wasm
CLANG=${CLANG:-clang}
TREE_SITTER=${TREE_SITTER:-tree-sitter}

dir() { go mod download -json "$1" | sed -n 's/^[[:space:]]*"Dir": "\(.*\)",$/\1/p'; }
rt=$(dir $RUNTIME)
py=$(dir $PYTHON)
ts=$(dir $TYPESCRIPT)
rs=$(dir $RUST)
html=$(dir $HTML)
css=$(dir $CSS)
swift=$(dir $SWIFT)
c=$(dir $C)
cpp=$(dir $CPP)
bash=$(dir $BASH)
java=$(dir $JAVA)
csharp=$(dir $CSHARP)
zig=$(dir $ZIG)
lua=$(dir $LUA)
kotlin=$(dir $KOTLIN)

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# Python 3.15 adds `lazy import` and `lazy from ... import` (PEP 810).
# Upstream's grammar predates them; regenerate it with `lazy` as a soft
# keyword, like `match` and `type`.
cp -R "$py" "$work/python"
chmod -R u+w "$work/python"
(cd "$work/python" && patch -s -p1 <"$here/python-lazy-imports.patch" && "$TREE_SITTER" generate >/dev/null 2>&1)

build() { # name language-function grammar-src-dir
	# Not every grammar has an external scanner.
	scanner=
	[ -f "$3/scanner.c" ] && scanner="$3/scanner.c"
	"$CLANG" --target=wasm32 -O2 -mbulk-memory -ffreestanding -nostdlib \
		-DHAVE_ENDIAN_H -DTSX_LANGUAGE="$2" -w \
		-isystem "$here/include" -I"$rt/include" -I"$rt/src" -I"$3" \
		-Wl,--no-entry -Wl,--strip-all -Wl,--stack-first -Wl,-z,stack-size=4194304 -Wl,--max-memory=1073741824 \
		"$here/shim.c" "$here/libc.c" "$rt/src/lib.c" "$3/parser.c" $scanner \
		-o "$out/$1.wasm"
}
build python tree_sitter_python "$work/python/src"
build typescript tree_sitter_typescript "$ts/typescript/src"
build tsx tree_sitter_tsx "$ts/tsx/src"
build rust tree_sitter_rust "$rs/src"
build html tree_sitter_html "$html/src"
build css tree_sitter_css "$css/src"
build swift tree_sitter_swift "$swift/src"
build c tree_sitter_c "$c/src"
build cpp tree_sitter_cpp "$cpp/src"
build bash tree_sitter_bash "$bash/src"
build java tree_sitter_java "$java/src"
build csharp tree_sitter_c_sharp "$csharp/src"
build zig tree_sitter_zig "$zig/src"
build lua tree_sitter_lua "$lua/src"
build kotlin tree_sitter_kotlin "$kotlin/src"

{
	echo "Third-party code compiled into these modules."
	echo
	for m in "tree-sitter runtime ($RUNTIME)|$rt/LICENSE" "tree-sitter-python ($PYTHON, patched: csrc/python-lazy-imports.patch)|$py/LICENSE" \
		"tree-sitter-typescript ($TYPESCRIPT)|$ts/LICENSE" "tree-sitter-rust ($RUST)|$rs/LICENSE" \
		"tree-sitter-html ($HTML)|$html/LICENSE" "tree-sitter-css ($CSS)|$css/LICENSE" \
		"tree-sitter-swift ($SWIFT)|$swift/LICENSE" "tree-sitter-c ($C)|$c/LICENSE" \
		"tree-sitter-cpp ($CPP)|$cpp/LICENSE" "tree-sitter-bash ($BASH)|$bash/LICENSE" \
		"tree-sitter-java ($JAVA)|$java/LICENSE" \
		"tree-sitter-c-sharp ($CSHARP)|$csharp/LICENSE" \
		"tree-sitter-zig ($ZIG)|$zig/LICENSE" \
		"tree-sitter-lua ($LUA)|$lua/LICENSE.md" \
		"tree-sitter-kotlin ($KOTLIN)|$kotlin/LICENSE"; do
		echo "== ${m%%|*}"
		echo
		cat "${m#*|}"
		echo
	done
} >"$out/LICENSES.txt"
ls -l "$out"
