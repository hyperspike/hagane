// Package treesitter parses source with tree-sitter grammars compiled to
// WebAssembly and run by wazero, so the client stays a static, cgo-free
// binary. Each grammar module bundles the tree-sitter runtime and imports
// nothing from the host: no files, clocks or network.
//
// A Parser owns one module instance and is not safe for concurrent use; use
// one per goroutine. Modules are compiled once per process (and cached on
// disk under the user cache directory when one is available).
//
// The modules are built from pinned sources by csrc/build.sh (`make
// grammars`); see docs/decisions/code-extraction.md.
package treesitter

import (
	"context"
	"embed"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

//go:embed wasm/*.wasm
var modules embed.FS

// Language is a grammar. Its fields are fixed after first use.
type Language struct {
	name string

	once     sync.Once
	compiled wazero.CompiledModule
	symbols  []string
	fields   []string
	err      error
}

// Grammars. TSX also parses JavaScript and JSX.
var (
	Python     = &Language{name: "python"}
	TypeScript = &Language{name: "typescript"}
	TSX        = &Language{name: "tsx"}
	Rust       = &Language{name: "rust"}
	HTML       = &Language{name: "html"}
	CSS        = &Language{name: "css"}
	Swift      = &Language{name: "swift"}
	C          = &Language{name: "c"}
	CPP        = &Language{name: "cpp"}
	Bash       = &Language{name: "bash"}
	Java       = &Language{name: "java"}
	CSharp     = &Language{name: "csharp"}
	Zig        = &Language{name: "zig"}
	Lua        = &Language{name: "lua"}
	Kotlin     = &Language{name: "kotlin"}
)

// Name is the grammar's name.
func (l *Language) Name() string { return l.name }

// MaxSource bounds one file's size. Larger files are almost always
// generated or bundled code.
const MaxSource = 4 << 20

// maxMemoryPages bounds an instance's linear memory (64 KiB pages): 1 GiB.
const maxMemoryPages = 16384

var (
	rtOnce sync.Once
	rt     wazero.Runtime
)

func wasmRuntime() wazero.Runtime {
	rtOnce.Do(func() {
		// No WithCloseOnContextDone: its checks inside compiled code make
		// parsing 2.8x slower. Files are bounded by MaxSource, and
		// cancellation is checked between files.
		cfg := wazero.NewRuntimeConfig().WithMemoryLimitPages(maxMemoryPages)
		if dir, err := os.UserCacheDir(); err == nil {
			if cache, err := wazero.NewCompilationCacheWithDir(filepath.Join(dir, "codeboard", "wazero")); err == nil {
				cfg = cfg.WithCompilationCache(cache)
			}
		}
		rt = wazero.NewRuntimeWithConfig(context.Background(), cfg)
	})
	return rt
}

func (l *Language) load(ctx context.Context) error {
	l.once.Do(func() {
		b, err := modules.ReadFile("wasm/" + l.name + ".wasm")
		if err != nil {
			l.err = err
			return
		}
		if l.compiled, err = wasmRuntime().CompileModule(context.WithoutCancel(ctx), b); err != nil {
			l.err = fmt.Errorf("compile %s grammar: %w", l.name, err)
			return
		}
		if n := len(l.compiled.ImportedFunctions()); n > 0 {
			l.err = fmt.Errorf("%s grammar imports %d host functions; it must import none", l.name, n)
			return
		}
		// Read the symbol and field tables once, from a throwaway instance.
		p, err := l.instantiate(ctx)
		if err != nil {
			l.err = err
			return
		}
		defer p.Close(ctx)
		if l.symbols, err = p.names(ctx, "tsx_symbol_count", "tsx_symbol_name", 0); err != nil {
			l.err = err
			return
		}
		// Field ids start at 1; 0 means no field.
		l.fields, l.err = p.names(ctx, "tsx_field_count", "tsx_field_name", 1)
	})
	return l.err
}

// Parser parses files of one language.
type Parser struct {
	lang                  *Language
	mod                   api.Module
	mem                   api.Memory
	srcFn, parseFn, bufFn api.Function
}

// NewParser instantiates lang's module.
func NewParser(ctx context.Context, lang *Language) (*Parser, error) {
	if err := lang.load(ctx); err != nil {
		return nil, err
	}
	return lang.instantiate(ctx)
}

func (l *Language) instantiate(ctx context.Context) (*Parser, error) {
	// An empty name lets any number of instances coexist in the runtime.
	mod, err := wasmRuntime().InstantiateModule(ctx, l.compiled, wazero.NewModuleConfig().WithName("").WithStartFunctions())
	if err != nil {
		return nil, fmt.Errorf("instantiate %s grammar: %w", l.name, err)
	}
	p := &Parser{lang: l, mod: mod, mem: mod.Memory(), srcFn: mod.ExportedFunction("tsx_src"),
		parseFn: mod.ExportedFunction("tsx_parse"), bufFn: mod.ExportedFunction("tsx_buf")}
	if p.mem == nil || p.srcFn == nil || p.parseFn == nil || p.bufFn == nil {
		_ = mod.Close(ctx)
		return nil, fmt.Errorf("%s grammar is missing its host interface", l.name)
	}
	return p, nil
}

// MemoryBytes is the instance's current linear memory. WebAssembly memory
// only grows, so it reflects the largest file parsed so far.
func (p *Parser) MemoryBytes() int {
	if p == nil || p.mem == nil {
		return 0
	}
	return int(p.mem.Size())
}

// Close releases the instance.
func (p *Parser) Close(ctx context.Context) {
	if p != nil && p.mod != nil {
		_ = p.mod.Close(context.WithoutCancel(ctx))
	}
}

func (p *Parser) names(ctx context.Context, countFn, nameFn string, first uint32) ([]string, error) {
	cnt, err := p.mod.ExportedFunction(countFn).Call(ctx)
	if err != nil {
		return nil, err
	}
	fn := p.mod.ExportedFunction(nameFn)
	out := make([]string, uint32(cnt[0])+first) // #nosec G115 -- wazero returns a wasm i32 result in the low 32 bits
	for i := first; i < uint32(len(out)); i++ { // #nosec G115 -- out has uint32(cnt[0])+first entries, made just above
		r, err := fn.Call(ctx, uint64(i))
		if err != nil {
			return nil, err
		}
		out[i] = p.cstring(uint32(r[0])) // #nosec G115 -- wazero returns a wasm i32 result (a pointer) in the low 32 bits
	}
	return out, nil
}

func (p *Parser) cstring(ptr uint32) string {
	if ptr == 0 {
		return ""
	}
	var b []byte
	for i := ptr; ; i++ {
		c, ok := p.mem.ReadByte(i)
		if !ok || c == 0 || len(b) > 256 {
			return string(b)
		}
		b = append(b, c)
	}
}

// ErrTooLarge reports a file over MaxSource.
var ErrTooLarge = errors.New("file too large to parse")

// errFailed reports that the module could not complete a parse (memory
// exhausted or a trap). The Parser must not be reused.
var errFailed = errors.New("parser failed")

const words = 6

// Parse parses src. After an error other than ErrTooLarge the Parser is
// closed and must be replaced.
func (p *Parser) Parse(ctx context.Context, src []byte) (*Tree, error) {
	if len(src) > MaxSource {
		return nil, ErrTooLarge
	}
	r, err := p.srcFn.Call(ctx, uint64(len(src)))
	if err != nil {
		return nil, p.fail(ctx, err)
	}
	if !p.mem.Write(uint32(r[0]), src) || (len(src) > 0 && r[0] == 0) { // #nosec G115 -- wazero returns a wasm i32 result (a pointer) in the low 32 bits
		return nil, p.fail(ctx, errFailed)
	}
	r, err = p.parseFn.Call(ctx, uint64(len(src)))
	if err != nil {
		return nil, p.fail(ctx, err)
	}
	n := uint32(r[0]) // #nosec G115 -- wazero returns a wasm i32 result (a node count) in the low 32 bits
	if n == 0xffffffff || n == 0 {
		return nil, p.fail(ctx, errFailed)
	}
	b, err := p.bufFn.Call(ctx)
	if err != nil {
		return nil, p.fail(ctx, err)
	}
	raw, ok := p.mem.Read(uint32(b[0]), n*words*4) // #nosec G115 -- wazero returns a wasm i32 result (a pointer) in the low 32 bits
	if !ok {
		return nil, p.fail(ctx, errFailed)
	}
	return p.decode(src, raw, int(n)), nil
}

func (p *Parser) fail(ctx context.Context, err error) error {
	p.Close(ctx)
	p.mod = nil
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("%s: %w", p.lang.name, err)
}

func (p *Parser) decode(src []byte, raw []byte, n int) *Tree {
	t := &Tree{src: src, lang: p.lang, nodes: make([]node, n)}
	last := make([]int32, n) // last child seen per node
	for i := range last {
		last[i] = -1
	}
	for i := range n {
		w := raw[i*words*4 : (i+1)*words*4]
		w0 := binary.LittleEndian.Uint32(w[0:])
		w5 := binary.LittleEndian.Uint32(w[20:])
		nd := node{
			sym: uint16(w0), field: uint16(w0 >> 16), parent: int32(binary.LittleEndian.Uint32(w[4:])), // #nosec G115 -- unpacks the symbol (low) and field (high) halves of one word
			start: binary.LittleEndian.Uint32(w[8:]), end: binary.LittleEndian.Uint32(w[12:]),
			startRow: binary.LittleEndian.Uint32(w[16:]), endRow: w5 & 0xffffff, flags: uint8(w5 >> 24),
			firstChild: -1, next: -1,
		}
		// Clamp offsets so a corrupt module cannot make Text panic.
		if nd.end > uint32(len(src)) { // #nosec G115 -- Parse refused src over MaxSource (4 MiB)
			nd.end = uint32(len(src)) // #nosec G115 -- as above
		}
		if nd.start > nd.end {
			nd.start = nd.end
		}
		if nd.parent >= int32(i) {
			nd.parent = -1
		}
		if nd.parent >= 0 {
			if prev := last[nd.parent]; prev >= 0 {
				t.nodes[prev].next = int32(i)
			} else {
				t.nodes[nd.parent].firstChild = int32(i)
			}
			last[nd.parent] = int32(i)
		}
		t.nodes[i] = nd
	}
	return t
}
