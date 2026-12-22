# Decision: tree-sitter runs as WebAssembly under wazero

Status: accepted, 2026-11-26. Code: `internal/extract/treesitter`.
Rebuild: `make grammars`.

Python, TypeScript/JavaScript, Rust, Swift, C, C++, HTML and CSS are parsed
with tree-sitter grammars.
The grammars are compiled to WebAssembly and run by
[wazero](https://github.com/tetratelabs/wazero), a pure-Go runtime. The
client stays a static `CGO_ENABLED=0` binary that cross-compiles with plain
`go build`. Native tree-sitter through cgo was the alternative.

## Measured

The benchmark used the same tree-sitter 0.25 runtime and Python grammar
built both ways. A C shim parses each file and flattens it in one call, so
both sides do identical work. The corpus was the Python 3.15 standard
library (695 files, 12.5 MB), on a 32-thread x86-64 machine. Both produced
identical output (1,531,394 named nodes).

| | 1 core | 32 workers |
| --- | --- | --- |
| Native (cgo, glibc malloc) | 1,050 ms (12 MB/s) | 90 ms (135-141 MB/s) |
| WebAssembly (wazero compiler) | 3,260 ms (3.8 MB/s) | 390-470 ms (27-32 MB/s) |

- **Speed:** WebAssembly is about 3x slower on one core and 4-5x slower in
  parallel.
- **Allocator (native only):** jemalloc did not help: equal on one core,
  about 7% faster in parallel. mimalloc was about 20% slower in parallel.
  The server never parses (clients extract), so the server image's
  allocator does not matter here.
- **Fixed costs of WebAssembly:** about 76 ms to compile the Python module
  cold (cached on disk afterwards) and 0.4 ms per instance.
- **Binary size:** the stripped binary grew from 32.0 MB to 39.8 MB with
  all four grammars and wazero.

**The real extractor (all nodes, Go-side tree):**

- About 3.5 MB/s per core.
- `codeboard graph extract` on all of `/usr/lib/python3.15`, including
  site-packages (8,172 files, 126 MB): 9.0 s on 8 workers.

## Decisions

- **WebAssembly, despite the speed gap.**
  - Typical repositories parse in well under a second either way. A 12 MB
    codebase takes about 0.1 s native and 0.4 s as WebAssembly.
  - The gap shows on very large monorepos, before any caching of unchanged
    files.
  - In exchange: no C toolchain in normal or release builds, no per-target
    cross compilers, no cgo in the server image, and a sandbox. Grammar
    code cannot reach the host (see below).
- **Self-contained modules.**
  - Each grammar is one module: the tree-sitter runtime, the grammar, a host
    interface (`csrc/shim.c`) and a minimal freestanding libc
    (`csrc/libc.c`: size-class allocator, string functions, stub stdio).
  - Modules import nothing. Loading fails if a module asks for any host
    function, so a grammar has no file, clock or network access.
  - Linear memory is capped at 1 GiB per instance. The 4 MiB shadow stack
    sits below the data, so an overflow traps instead of corrupting the
    heap.
- **One call per file.**
  - `tsx_parse` walks the tree inside the module and writes every node
    (named and anonymous) as six 32-bit words: symbol and field, parent,
    byte range, rows and flags.
  - Go rebuilds child and sibling links from that.
  - The symbol and field name tables are read once per language.
- **No `WithCloseOnContextDone`.**
  - wazero's cancellation checks inside compiled code made parsing 2.8x
    slower (1.23 vs 3.49 MB/s per core).
  - Files over 4 MiB (`MaxSource`) are skipped with a warning, which bounds
    one parse. Cancellation is checked between files.
- **Parallelism and memory.**
  - `ParseFiles` runs at most 8 workers (`MaxWorkers`), each with one
    instance per language.
  - An instance needs about 60 times the size of the largest file it has
    parsed (96 MB after a 1.5 MB file), and WebAssembly memory never
    shrinks. So:
    - files over 512 KiB parse one at a time;
    - an instance past 32 MiB is replaced after its parse.
  - Peak RSS on a 394 MB node_modules tree (24,282 files) fell from 6.2 GB
    to 2.7 GB, at the same speed. The rest is mostly Go GC headroom over
    about 1.2 GB live.
  - Uses are de-duplicated per declaration as they are recorded, which cut
    Python 3.15's peak from 1.6 GB to 1.3 GB.
  - Results come back in path order, so output stays deterministic.
  - A module trap (memory exhausted) costs that file and that instance; the
    next file gets a fresh instance.
- **Pinned, reproducible grammars, committed as built.**
  - `csrc/build.sh` fetches pinned module versions through the Go module
    proxy, checked against the checksum database:
    - runtime: `go-tree-sitter` v0.25.0;
    - `tree-sitter-python` v0.25.0;
    - `tree-sitter-typescript` v0.23.2;
    - `tree-sitter-rust` v0.24.2;
    - `tree-sitter-html` v0.23.2 (92 KB as WebAssembly);
    - `tree-sitter-css` v0.25.0 (217 KB).
  - It compiles them with clang's wasm32 target and writes
    `wasm/LICENSES.txt` (all MIT).
  - The `.wasm` files are committed, like sqlc output. Rebuilding with the
    same clang reproduces them byte for byte.
  - It needs clang/wasm-ld with wasm32 and, for the Python patch, the
    tree-sitter CLI with node. wasi-sdk is not needed.
- **Python 3.15 grammar patch.**
  - `tree-sitter-python` 0.25 predates PEP 810. Every parse error in the
    Python 3.15 standard library (27 files) was a `lazy import`.
  - `csrc/python-lazy-imports.patch` adds an optional `lazy` to both import
    forms and makes `lazy` a soft keyword like `match` and `type`, so
    `lazy = 1` and `lazy(x)` still parse.
  - With it, the 3.15 standard library parses without errors.

## Revisit

If extraction time on very large repositories becomes a problem, first cache
parsed files by content hash between commits. Then consider a cgo build tag
with native grammars for clients that can carry a C toolchain. The
extractors use only `treesitter.Tree` and do not depend on the runtime.
