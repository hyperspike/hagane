package analyze

import (
	"bytes"
	"cmp"
	"context"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/bash"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
	"github.com/hyperspike/hagane/internal/codeboard/findings"
)

// Codeboard's security rules for languages other than Go, matched on
// tree-sitter trees (src_*.go). There are no types here, so a rule matches
// only what the syntax shows: a value is constant when it is a string
// literal without interpolation holes (or literals joined with +, or an
// ALL_CAPS name, by convention a constant), and anything else is not. Each
// rule is precise rather than complete, as the Go rules are: a missed case
// is better than a false finding. Test and generated files are skipped.

// SourceTool names the findings Source produces; an upload of them
// replaces the branch's earlier ones.
const SourceTool = "codeboard-source"

// SourceVersion is the rule set's version, sent as the tool version. Bump
// it with any change to a rule or how findings are mapped.
const SourceVersion = "1"

// Rules beyond the Go set's (TLSInsecure, SQLBuilt and ShellBuilt, whose
// names the same patterns in other languages share).
const (
	ruleCodeEval    = "code-eval"
	ruleDeserialize = "unsafe-deserialization"
	rulePipeShell   = "pipe-to-shell"
)

var (
	ruleTLS   = TLSInsecure.Name
	ruleSQL   = SQLBuilt.Name
	ruleShell = ShellBuilt.Name
)

// SourceRules lists Source's rules by name, with their category.
func SourceRules() map[string]string {
	out := map[string]string{}
	for _, r := range []string{ruleTLS, ruleSQL, ruleShell, ruleCodeEval, ruleDeserialize, rulePipeShell} {
		out[r] = findings.Security
	}
	return out
}

// srcLang is one language's grammar, test-file convention and rules.
type srcLang struct {
	grammar *ts.Language
	test    func(rel string) bool
	check   func(f *srcFile)
	flow    *flowSpec // nil: no summaries
}

var (
	pythonLang = &srcLang{ts.Python, pyTest, checkPython, pyFlow}
	tsLang     = &srcLang{ts.TypeScript, jsTest, checkJS, jsFlow}
	tsxLang    = &srcLang{ts.TSX, jsTest, checkJS, jsFlow}
	javaLang   = &srcLang{ts.Java, jvmTest, checkJava, javaFlow}
	kotlinLang = &srcLang{ts.Kotlin, jvmTest, checkKotlin, kotlinFlow}
	csLang     = &srcLang{ts.CSharp, csTest, checkCSharp, nil}
	rustLang   = &srcLang{ts.Rust, rustTest, checkRust, nil}
	bashLang   = &srcLang{ts.Bash, bashTest, checkBash, nil}
)

// langFor picks a file's language by its name; extensionless shell
// scripts are found by their shebang (Source).
func langFor(name string) *srcLang {
	base := path.Base(name)
	if strings.Contains(base, ".min.") || strings.HasSuffix(base, ".d.ts") || strings.HasSuffix(base, ".d.mts") ||
		strings.HasSuffix(base, ".d.cts") {
		return nil
	}
	switch path.Ext(base) {
	case ".py":
		return pythonLang
	case ".ts", ".mts", ".cts":
		return tsLang
	case ".tsx", ".js", ".jsx", ".mjs", ".cjs":
		return tsxLang
	case ".java":
		return javaLang
	case ".kt", ".kts":
		return kotlinLang
	case ".cs":
		return csLang
	case ".rs":
		return rustLang
	case ".sh", ".bash":
		return bashLang
	}
	return nil
}

// generatedName reports files their names mark as generated: among them
// the Gradle and Maven wrappers, which `gradle wrapper` and `mvn wrapper`
// write.
func generatedName(rel string) bool {
	base := path.Base(rel)
	if base == "gradlew" || base == "mvnw" {
		return true
	}
	for _, s := range []string{".g.cs", ".Designer.cs", ".generated.cs", "_pb2.py", "_pb2_grpc.py", ".pb.ts", ".pb.js",
		"_pb.js", "_pb.ts", "_grpc_pb.js"} {
		if strings.HasSuffix(base, s) {
			return true
		}
	}
	return false
}

// skipSource reports a generated or minified file, read before parsing so
// a large bundle costs no parse.
func skipSource(fsys fs.FS, rel string) bool {
	src, err := fs.ReadFile(fsys, rel)
	if err != nil {
		return false // ParseFiles warns
	}
	return extract.IsGenerated(src) || minified(src)
}

// minified reports source with lines too long to be written by hand: a
// bundle or a minified file under a name that does not say so.
func minified(src []byte) bool {
	if len(src) < 2048 {
		return false
	}
	lines := bytes.Count(src, []byte("\n")) + 1
	return len(src)/lines > 300
}

// Source runs the rules over the corpus files of opts in the languages it
// knows, and returns the findings (sorted by path, line, rule and
// message), how many files it analysed, and warnings for files it could
// not read or parse.
//
// A finding is suppressed (still returned, with Suppressed set) by a
// comment on its first or last line (or an eslint-disable-next-line
// comment on the line above) holding: nosec (Bandit, gosec, "# nosec",
// "// #nosec") or NOSONAR, for every rule; a bare nolint, noqa or
// eslint-disable-line, for every rule; or one of them, or pylint:
// disable=, naming the rule, codeboard, or the other linter's name for the
// rule (ruleAliases): nolint:code-eval, nolint:codeboard, noqa: S602,
// eslint-disable-line no-eval, pylint: disable=eval-used. Matching is
// case-insensitive.
func Source(ctx context.Context, opts extract.Options) ([]findings.Finding, int, []string, error) {
	out, files, _, warnings, err := source(ctx, opts)
	return out, files, warnings, err
}

// source is Source, with the files' function summaries for the graph
// rules' data flow (FileFlow), in the languages srcFlow knows.
func source(ctx context.Context, opts extract.Options) ([]findings.Finding, int, []FileFlow, []string, error) {
	fsys := extract.FSOf(opts)
	var paths []string
	langs := map[string]*srcLang{}
	err := extract.WalkFiles(fsys, opts, func(name string) bool {
		return langFor(name) != nil || path.Ext(name) == ""
	}, func(rel string) error {
		l := langFor(rel)
		if l == nil {
			if path.Ext(rel) != "" || !bash.IsScript(fsys, rel) {
				return nil
			}
			l = bashLang
		}
		if l.test(rel) || generatedName(rel) || skipSource(fsys, rel) {
			return nil
		}
		paths = append(paths, rel)
		langs[rel] = l
		return nil
	})
	if err != nil {
		return nil, 0, nil, nil, err
	}
	type result struct {
		found []findings.Finding
		flow  FileFlow
	}
	results, ok, warnings, err := ts.ParseFiles(ctx, fsys, paths, func(rel string) *ts.Language { return langs[rel].grammar },
		func(rel string, tree *ts.Tree) result {
			f := &srcFile{rel: rel, tree: tree, root: tree.Root()}
			langs[rel].check(f)
			f.suppress()
			return result{f.out, srcFlow(f, langs[rel].flow)}
		})
	if err != nil {
		return nil, 0, nil, nil, err
	}
	out := []findings.Finding{}
	var flows []FileFlow
	files := 0
	for i, r := range results {
		if !ok[i] {
			continue
		}
		files++
		out = append(out, r.found...)
		if len(r.flow.Funcs) > 0 {
			flows = append(flows, r.flow)
		}
	}
	slices.SortFunc(out, func(a, b findings.Finding) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), cmp.Compare(a.StartLine, b.StartLine), strings.Compare(a.RuleID, b.RuleID),
			strings.Compare(a.Message, b.Message))
	})
	return out, files, flows, warnings, nil
}

// srcFile is one parsed file and its findings.
type srcFile struct {
	rel  string
	tree *ts.Tree
	root ts.Node
	out  []findings.Finding
	at   []ts.Node // the node each finding was reported at
}

// report adds a finding at n.
func (f *srcFile) report(n ts.Node, rule, msg string) {
	level := findings.LevelWarn
	if rule == ruleTLS {
		level = findings.LevelError
	}
	for _, o := range f.out {
		if o.RuleID == rule && o.StartLine == n.StartLine() && o.Message == msg {
			return
		}
	}
	f.out = append(f.out, findings.Finding{RuleID: rule, Level: level, Category: findings.Security, Path: f.rel,
		StartLine: n.StartLine(), EndLine: n.EndLine(), Message: msg})
	f.at = append(f.at, n)
}

// suppress marks the findings a comment on their first or last line
// suppresses, or an eslint-disable-next-line comment on the line above.
func (f *srcFile) suppress() {
	if len(f.out) == 0 {
		return
	}
	notes := map[int][]string{}
	f.root.Walk(func(n ts.Node) bool {
		if strings.Contains(n.Kind(), "comment") {
			text := n.Text()
			for l := n.StartLine(); l <= n.EndLine(); l++ {
				notes[l] = append(notes[l], text)
			}
			if strings.Contains(text, "disable-next-line") {
				notes[n.EndLine()+1] = append(notes[n.EndLine()+1], strings.ReplaceAll(text, "disable-next-line", "disable-line"))
			}
			return false
		}
		return true
	})
	for i := range f.out {
		o := &f.out[i]
		o.Suppressed = srcSuppressed(notes[o.StartLine], o.RuleID) || o.EndLine != o.StartLine && srcSuppressed(notes[o.EndLine], o.RuleID)
	}
}

// ruleAliases are other linters' names for the rules, as their
// suppression comments name them: Ruff's flake8-bandit codes, Pylint's
// and ESLint's rule names.
var ruleAliases = map[string]string{
	"s102": ruleCodeEval, "s307": ruleCodeEval, "eval-used": ruleCodeEval, "exec-used": ruleCodeEval,
	"no-eval": ruleCodeEval, "no-new-func": ruleCodeEval, "no-implied-eval": ruleCodeEval,
	"security/detect-eval-with-expression": ruleCodeEval,
	"s602":                                 ruleShell, "s604": ruleShell, "s605": ruleShell, "security/detect-child-process": ruleShell,
	"s301": ruleDeserialize, "s506": ruleDeserialize,
	"s501": ruleTLS, "s323": ruleTLS,
	"s608": ruleSQL,
}

// suppressors are the comment markers that name rules to suppress:
// whether one naming none suppresses every rule, and how its names are
// read.
var suppressors = []struct {
	marker string
	bare   bool
	names  func(list string) []string
}{
	{"nolint", true, firstField},               // nolint:a,b // why
	{"noqa", true, noqaCodes},                  // noqa: S602, E501
	{"eslint-disable-line", true, eslintNames}, // eslint-disable-line no-eval, x -- why
	{"pylint: disable", false, firstField},     // pylint: disable=eval-used,exec-used
	{"pylint:disable", false, firstField},
}

func firstField(list string) []string {
	f := strings.Fields(list)
	if len(f) == 0 {
		return nil
	}
	return strings.Split(f[0], ",")
}

// noqaCodes are the codes flake8 reads after noqa: letters then digits.
func noqaCodes(list string) []string {
	var out []string
	for _, c := range strings.FieldsFunc(list, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
		i := strings.IndexFunc(c, func(r rune) bool { return r < 'a' || r > 'z' })
		if i < 1 || strings.TrimLeft(c[i:], "0123456789") != "" || i == len(c) {
			break
		}
		out = append(out, c)
	}
	return out
}

func eslintNames(list string) []string {
	list, _, _ = strings.Cut(list, "--")
	var out []string
	for _, n := range strings.Split(list, ",") {
		if n = strings.TrimSpace(n); n != "" {
			out = append(out, n)
		}
	}
	return out
}

// srcSuppressed reports whether one of the comments suppresses rule (see
// Source).
func srcSuppressed(comments []string, rule string) bool {
	for _, c := range comments {
		text := strings.ToLower(c)
		if strings.Contains(text, "nosec") || strings.Contains(text, "nosonar") {
			return true
		}
		for _, s := range suppressors {
			for rest := text; ; {
				i := strings.Index(rest, s.marker)
				if i < 0 {
					break
				}
				before := rest[:i]
				rest = rest[i+len(s.marker):]
				if before != "" && isWordByte(before[len(before)-1]) || rest != "" && isWordByte(rest[0]) {
					continue // part of a longer word
				}
				var list string
				switch {
				case strings.HasPrefix(rest, ":"), strings.HasPrefix(rest, "="):
					list = rest[1:]
				case strings.HasPrefix(strings.TrimLeft(rest, " "), "="):
					list = strings.TrimLeft(rest, " ")[1:]
				case s.marker == "eslint-disable-line" && strings.HasPrefix(rest, " "):
					list = rest
				}
				names := s.names(list)
				if len(names) == 0 && s.bare {
					return true
				}
				for _, name := range names {
					if name == rule || name == "codeboard" || ruleAliases[name] == rule {
						return true
					}
				}
			}
		}
	}
	return false
}

func isWordByte(b byte) bool {
	return b == '_' || b == '-' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}

// Helpers the languages share.

// allCaps reports a name written as a constant: CONSTANT_NAME.
func allCaps(s string) bool {
	letters := 0
	for _, r := range s {
		switch {
		case r >= 'A' && r <= 'Z':
			letters++
		case r == '_' || r >= '0' && r <= '9':
		default:
			return false
		}
	}
	return letters >= 2
}

// binOp is a binary node's operator: its first anonymous child after the
// first named one.
func binOp(n ts.Node) string {
	seen := false
	for _, c := range n.Children() {
		if c.Named() {
			if seen {
				break
			}
			seen = true
			continue
		}
		if seen {
			return c.Kind()
		}
	}
	return ""
}

// operands are a binary node's named children, comments left out.
func operands(n ts.Node) []ts.Node {
	return slices.DeleteFunc(n.NamedChildren(), func(c ts.Node) bool { return strings.Contains(c.Kind(), "comment") })
}

// readsAsSQLText reports whether the string literal text within n reads as
// a SQL statement (the words readsAsSQL looks for in Go).
func readsAsSQLText(n ts.Node) bool {
	var b strings.Builder
	n.Walk(func(c ts.Node) bool {
		k := c.Kind()
		if len(c.NamedChildren()) == 0 && (strings.Contains(k, "string") || strings.Contains(k, "fragment") ||
			strings.Contains(k, "content")) {
			b.WriteString(" " + c.Text() + " ")
		}
		return true
	})
	s := " " + strings.Join(strings.FieldsFunc(strings.ToLower(b.String()), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_'
	}), " ") + " "
	for _, kw := range []string{" select ", " insert into ", " update ", " delete from ", " where ", " from ", " order by ",
		" values "} {
		if strings.Contains(s, kw) {
			return true
		}
	}
	return false
}

// lastName is the last identifier of a dotted or member expression's text
// (exec in Runtime.getRuntime().exec).
func lastName(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexAny(s, ".:>"); i >= 0 {
		s = s[i+1:]
	}
	return strings.TrimSpace(s)
}

// shellNames are shells that run a -c script or a script on stdin.
var shellNames = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "ash": true}

// Messages, shared by the languages.
const (
	msgSQL      = "SQL passed to %s is built from non-constant values: pass them as query parameters instead"
	msgShell    = "the command %s runs is built from non-constant values: a value with shell syntax in it runs as a command; run the program directly with its arguments"
	msgEval     = "%s runs code built from a non-constant value: whoever controls the value runs code"
	msgTLSTrust = "%s accepts every certificate: TLS certificates are not verified, so anyone on the path can impersonate the server"
)
