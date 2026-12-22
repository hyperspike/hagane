package analyze

import (
	"cmp"
	"context"
	"go/ast"
	"io/fs"
	"slices"
	"strings"
	"time"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/appends"
	"golang.org/x/tools/go/analysis/passes/assign"
	"golang.org/x/tools/go/analysis/passes/atomic"
	"golang.org/x/tools/go/analysis/passes/bools"
	"golang.org/x/tools/go/analysis/passes/copylock"
	"golang.org/x/tools/go/analysis/passes/deepequalerrors"
	"golang.org/x/tools/go/analysis/passes/defers"
	"golang.org/x/tools/go/analysis/passes/directive"
	"golang.org/x/tools/go/analysis/passes/errorsas"
	"golang.org/x/tools/go/analysis/passes/hostport"
	"golang.org/x/tools/go/analysis/passes/httpresponse"
	"golang.org/x/tools/go/analysis/passes/ifaceassert"
	"golang.org/x/tools/go/analysis/passes/lostcancel"
	"golang.org/x/tools/go/analysis/passes/nilfunc"
	"golang.org/x/tools/go/analysis/passes/nilness"
	"golang.org/x/tools/go/analysis/passes/printf"
	"golang.org/x/tools/go/analysis/passes/reflectvaluecompare"
	"golang.org/x/tools/go/analysis/passes/shift"
	"golang.org/x/tools/go/analysis/passes/sigchanyzer"
	"golang.org/x/tools/go/analysis/passes/slog"
	"golang.org/x/tools/go/analysis/passes/sortslice"
	"golang.org/x/tools/go/analysis/passes/sqlrowserr"
	"golang.org/x/tools/go/analysis/passes/stdmethods"
	"golang.org/x/tools/go/analysis/passes/stringintconv"
	"golang.org/x/tools/go/analysis/passes/structtag"
	"golang.org/x/tools/go/analysis/passes/testinggoroutine"
	"golang.org/x/tools/go/analysis/passes/tests"
	"golang.org/x/tools/go/analysis/passes/timeformat"
	"golang.org/x/tools/go/analysis/passes/unmarshal"
	"golang.org/x/tools/go/analysis/passes/unreachable"
	"golang.org/x/tools/go/analysis/passes/unsafeptr"
	"golang.org/x/tools/go/analysis/passes/unusedresult"
	"golang.org/x/tools/go/analysis/passes/waitgroup"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
	"github.com/hyperspike/hagane/internal/codeboard/findings"
)

// Tool names the findings Analyze produces; an upload of them replaces the
// branch's earlier ones.
const Tool = "codeboard-go"

// Version is the analyser set's version, sent as the tool version. Bump it
// with any change to the set, a rule or how findings are mapped, so the
// branch's findings come from one set (the next sync's upload replaces
// them all).
const Version = "2"

// vet are go vet's analysers, and a few of gopls's (deepequalerrors,
// nilness, reflectvaluecompare, sortslice, sqlrowserr). The standard
// library's types are known (embedded in the extractor); other imports'
// are not, so before they run, fill gives every expression go/types could
// not check a type, and a diagnostic touching an unknown type is dropped
// (unknown.go). An analyser that still fails on a package (printf's
// interface search fails on some packages with unknown types) is skipped
// there, with a warning. nilness runs apart (ssaVet). unusedwrite is left
// out: it reports writes to fields that unknown code may read. Analysers
// that read other files (asmdecl, buildtag, cgocall, framepointer) or the
// module's Go version (stdversion, loopclosure) are left out too, as is
// composite, a style check.
var vet = []*analysis.Analyzer{
	appends.Analyzer, assign.Analyzer, atomic.Analyzer, bools.Analyzer, copylock.Analyzer,
	deepequalerrors.Analyzer, defers.Analyzer, directive.Analyzer, errorsas.Analyzer, hostport.Analyzer,
	httpresponse.Analyzer, ifaceassert.Analyzer, lostcancel.Analyzer, nilfunc.Analyzer,
	printf.Analyzer, reflectvaluecompare.Analyzer, shift.Analyzer, sigchanyzer.Analyzer, slog.Analyzer,
	sortslice.Analyzer, sqlrowserr.Analyzer, stdmethods.Analyzer, stringintconv.Analyzer, structtag.Analyzer,
	testinggoroutine.Analyzer, tests.Analyzer, timeformat.Analyzer, unmarshal.Analyzer, unreachable.Analyzer,
	unsafeptr.Analyzer, unusedresult.Analyzer, waitgroup.Analyzer,
}

// ssaVet are the analysers built on SSA, which run on the package without
// the functions that touch unknown types (withoutUnknown).
var ssaVet = []*analysis.Analyzer{nilness.Analyzer}

// security are Codeboard's own rules (rules.go).
var security = []*analysis.Analyzer{TLSInsecure, SQLBuilt, ShellBuilt}

// Rules lists the analysers by name, with their category.
func Rules() map[string]string {
	out := map[string]string{}
	for _, a := range slices.Concat(vet, ssaVet) {
		out[a.Name] = findings.Correctness
	}
	for _, a := range security {
		out[a.Name] = findings.Security
	}
	return out
}

// Result is one analysis of a commit.
type Result struct {
	Run      findings.Run
	Packages int
	Duration time.Duration
	Warnings []string
	// Flows are the packages' function summaries, for the graph rules.
	Flows []FileFlow
}

// Options are an analysis's inputs besides the commit's files.
type Options struct {
	// ModCache is the Go module cache to read required modules' types
	// from (golang.Deps); empty leaves them unknown.
	ModCache string
	// Files is the commit's extraction, as a sync made it, for the graph
	// rules; nil extracts the commit with every language's extractor.
	Files []codegraph.File
}

// Go analyses the Go packages of opts (a commit's files, as extraction
// reads them).
func Go(ctx context.Context, opts extract.Options, o Options) (Result, error) {
	start := time.Now()
	pkgs, warnings, err := golang.TypeChecked(ctx, opts, golang.Deps{ModCache: o.ModCache})
	if err != nil {
		return Result{}, err
	}
	res := Result{Run: findings.Run{Tool: Tool, Version: Version, Findings: []findings.Finding{}}, Packages: len(pkgs),
		Warnings: warnings}
	fsys := extract.FSOf(opts)
	for _, tp := range pkgs {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		p := Package{Fset: tp.Fset, Files: tp.Files, Paths: tp.Paths, Pkg: tp.Pkg, Info: tp.Info}
		found, flows := analyzeFlows(p, func(name string) ([]byte, error) {
			return fs.ReadFile(fsys, name)
		}, &res.Warnings)
		res.Run.Findings = append(res.Run.Findings, found...)
		res.Flows = append(res.Flows, flows...)
	}
	slices.SortFunc(res.Run.Findings, func(a, b findings.Finding) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), cmp.Compare(a.StartLine, b.StartLine), strings.Compare(a.RuleID, b.RuleID),
			strings.Compare(a.Message, b.Message))
	})
	res.Duration = time.Since(start)
	return res, nil
}

// Analyze runs the set on one package and returns its findings. Generated
// files are skipped, and the security rules skip test files.
func Analyze(p Package, readFile func(string) ([]byte, error), warnings *[]string) []findings.Finding {
	out, _ := analyzeFlows(p, readFile, warnings)
	return out
}

// analyzeFlows is Analyze, with the package's function summaries for the
// graph rules' data flow (FileFlow).
func analyzeFlows(p Package, readFile func(string) ([]byte, error), warnings *[]string) ([]findings.Finding, []FileFlow) {
	var out []findings.Finding
	sinks := map[string][]goSink{}
	gen, test := map[string]bool{}, map[string]bool{}
	notes := map[string]map[int][]string{} // path -> line -> comments on it
	for i, f := range p.Files {
		path := p.Paths[i]
		gen[path] = ast.IsGenerated(f)
		test[path] = strings.HasSuffix(path, "_test.go")
		for _, cg := range f.Comments {
			for _, c := range cg.List {
				line := p.Fset.Position(c.Slash).Line
				if notes[path] == nil {
					notes[path] = map[int][]string{}
				}
				notes[path][line] = append(notes[path][line], c.Text)
			}
		}
	}
	add := func(diags []Diagnostic, category string) {
		for _, d := range diags {
			if gen[d.Path] || category == findings.Security && test[d.Path] {
				continue
			}
			level := findings.LevelWarn
			if d.Analyzer == TLSInsecure.Name {
				level = findings.LevelError
			}
			out = append(out, findings.Finding{RuleID: d.Analyzer, Level: level, Category: category, Path: d.Path,
				StartLine: d.Line, EndLine: d.EndLine, Message: d.Message,
				Suppressed: suppressed(notes[d.Path][d.Line], d.Analyzer, category)})
		}
	}
	diags, w := run(p, security, readFile)
	add(diags, findings.Security)
	for _, d := range diags {
		if slices.Contains(reachable, d.Analyzer) {
			sinks[d.Path] = append(sinks[d.Path], goSink{rule: d.Analyzer, line: d.Line, pos: d.pos})
		}
	}
	flows := goFlows(p, func(path string) bool { return gen[path] || test[path] }, sinks)
	*warnings = append(*warnings, w...)
	fill(p)
	unknown := unknownSpans(p)
	diags, w = run(p, vet, readFile)
	more, w2 := run(withoutUnknown(p, unknown), ssaVet, readFile)
	diags, w = append(diags, more...), append(w, w2...)
	diags = slices.DeleteFunc(diags, func(d Diagnostic) bool {
		pos, end := widen(p, d.pos, d.end)
		return touchesUnknown(unknown, pos, end)
	})
	add(diags, findings.Correctness)
	*warnings = append(*warnings, w...)
	return out, flows
}

// suppressed reports whether a comment on the finding's line suppresses
// it, as golangci-lint and gosec read them: //nolint (every linter), or
// naming the analyser, govet, gosec (security rules) or codeboard; and
// #nosec for the security rules.
func suppressed(comments []string, analyzer, category string) bool {
	for _, c := range comments {
		text := strings.TrimSpace(strings.TrimPrefix(c, "//"))
		if category == findings.Security && strings.Contains(text, "#nosec") {
			return true
		}
		rest, ok := strings.CutPrefix(text, "nolint")
		if !ok {
			continue
		}
		if rest == "" || rest[0] == ' ' || rest[0] == '/' {
			return true // every linter
		}
		if rest[0] != ':' {
			continue
		}
		list, _, _ := strings.Cut(rest[1:], " ")
		for _, name := range strings.Split(list, ",") {
			switch strings.TrimSpace(name) {
			case analyzer, "codeboard", "govet":
				return true
			case "gosec":
				if category == findings.Security {
					return true
				}
			}
		}
	}
	return false
}

// Commit is every analysis of a commit: one run per tool.
type Commit struct {
	Runs     []findings.Run
	Packages int // Go packages
	Files    int // other source files
	Duration time.Duration
	Warnings []string
}

// All analyses a commit's Go packages (tool Tool), its other source files
// (tool SourceTool) and its graph (tool GraphTool).
func All(ctx context.Context, opts extract.Options, o Options) (Commit, error) {
	start := time.Now()
	g, err := Go(ctx, opts, o)
	if err != nil {
		return Commit{}, err
	}
	src, files, srcFlows, warnings, err := source(ctx, opts)
	if err != nil {
		return Commit{}, err
	}
	warnings = append(g.Warnings, warnings...)
	graph := o.Files
	if graph == nil {
		res, err := extract.Extract(ctx, opts, languages.All()...)
		if err != nil {
			return Commit{}, err
		}
		graph = res.Files
		warnings = append(warnings, res.Warnings...)
	}
	return Commit{
		Runs: []findings.Run{g.Run, {Tool: SourceTool, Version: SourceVersion, Findings: src},
			{Tool: GraphTool, Version: GraphVersion, Findings: Graph(opts, graph, slices.Concat(g.Run.Findings, src),
				slices.Concat(g.Flows, srcFlows))}},
		Packages: g.Packages, Files: files, Duration: time.Since(start), Warnings: warnings,
	}, nil
}
