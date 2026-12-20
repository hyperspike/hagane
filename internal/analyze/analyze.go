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
	"golang.org/x/tools/go/analysis/passes/assign"
	"golang.org/x/tools/go/analysis/passes/bools"
	"golang.org/x/tools/go/analysis/passes/ifaceassert"
	"golang.org/x/tools/go/analysis/passes/nilfunc"
	"golang.org/x/tools/go/analysis/passes/shift"
	"golang.org/x/tools/go/analysis/passes/structtag"
	"golang.org/x/tools/go/analysis/passes/unreachable"

	"vouchersecurity.com/codeboard/internal/extract"
	"vouchersecurity.com/codeboard/internal/extract/golang"
	"vouchersecurity.com/codeboard/internal/findings"
)

// Tool names the findings Analyze produces; an upload of them replaces the
// branch's earlier ones.
const Tool = "codeboard-go"

// Version is the analyser set's version, sent as the tool version. Bump it
// with any change to the set, a rule or how findings are mapped, so the
// branch's findings come from one set (the next sync's upload replaces
// them all).
const Version = "1"

// vet are go vet's analysers that need no types from outside the
// repository to be right: with an import's types unknown they report
// nothing, never a false finding. Those built on SSA (nilness,
// unusedwrite) are left out: building SSA fails for a whole package once
// one composite literal has an unknown type, as &tls.Config{} has here.
// So is stringintconv, which panics on unknown types in most packages.
var vet = []*analysis.Analyzer{
	assign.Analyzer, bools.Analyzer, ifaceassert.Analyzer, nilfunc.Analyzer, shift.Analyzer, structtag.Analyzer,
	unreachable.Analyzer,
}

// security are Codeboard's own rules (rules.go).
var security = []*analysis.Analyzer{TLSInsecure, SQLBuilt, ShellBuilt}

// Rules lists the analysers by name, with their category.
func Rules() map[string]string {
	out := map[string]string{}
	for _, a := range vet {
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
}

// Go analyses the Go packages of opts (a commit's files, as extraction
// reads them).
func Go(ctx context.Context, opts extract.Options) (Result, error) {
	start := time.Now()
	pkgs, warnings, err := golang.TypeChecked(ctx, opts)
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
		res.Run.Findings = append(res.Run.Findings, Analyze(p, func(name string) ([]byte, error) {
			return fs.ReadFile(fsys, name)
		}, &res.Warnings)...)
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
	var out []findings.Finding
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
	diags, w := run(p, vet, readFile)
	add(diags, findings.Correctness)
	*warnings = append(*warnings, w...)
	diags, w = run(p, security, readFile)
	add(diags, findings.Security)
	*warnings = append(*warnings, w...)
	return out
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
