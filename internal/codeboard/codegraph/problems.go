package codegraph

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Problem kinds a todo can cite (docs/decisions/todos.md): problems the
// graph computes, each with a key that stays the same across commits.
const (
	// ProblemRule is a rule violation; its key is RuleViolation.Key.
	ProblemRule = "rule"
	// ProblemCycle is an import cycle; its key is CycleKey of its members.
	ProblemCycle = "cycle"
	// ProblemHotspot is a hotspot; its key is the function's node key.
	ProblemHotspot = "hotspot"
	// ProblemFinding is an imported finding; its key is FindingKey.
	ProblemFinding = "finding"
)

// ProblemKinds lists the kinds, for validation and descriptions.
var ProblemKinds = []string{ProblemRule, ProblemCycle, ProblemHotspot, ProblemFinding}

// FindingKey identifies a finding across uploads: its tool and
// fingerprint.
func FindingKey(tool, fingerprint string) string { return tool + "|" + fingerprint }

// CycleKey identifies an import cycle by its members, which are sorted.
func CycleKey(members []string) string { return strings.Join(members, ",") }

// ProblemRef names a problem.
type ProblemRef struct {
	Kind string `json:"kind"`
	Key  string `json:"key"`
}

// Problem is what a graph says about a problem a todo cites.
type Problem struct {
	ProblemRef
	// Found is whether the graph still has the problem.
	Found bool `json:"found"`
	// Title is a one-line description; Reason is a rule's comment.
	Title  string `json:"title,omitempty"`
	Reason string `json:"reason,omitempty"`
	// Subjects are the modules or nodes the problem is about.
	Subjects []string `json:"subjects,omitempty"`
	// Evidence is the problem's facts, one per line, without line numbers
	// or change counts (which move with unrelated edits): each import of
	// a chain or cycle; a hotspot's complexity, nesting, file and length.
	// A todo pins them when created; when they differ later, its evidence
	// is stale.
	Evidence []string `json:"evidence,omitempty"`
	// Where gives the lines the evidence is at now, for reading.
	Where []string `json:"where,omitempty"`
	// Unavailable, when set, says why the caller cannot see whether the
	// problem is there (findings need writer on the scope); Found is then
	// false and means nothing.
	Unavailable string `json:"unavailable,omitempty"`
}

// Problems looks up problems in ref's graph. Each kind is computed once
// per call, however many problems of it are asked for. A problem the
// graph does not have comes back with Found false.
func (s *Service) Problems(ctx context.Context, p access.Caller, ref GraphRef, refs []ProblemRef) (Graph, []Problem, error) {
	out := make([]Problem, len(refs))
	for i, r := range refs {
		out[i].ProblemRef = r
	}
	g, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		want := map[string]bool{}
		var hotKeys, findingKeys []string
		for _, r := range refs {
			want[r.Kind] = true
			switch r.Kind {
			case ProblemHotspot:
				hotKeys = append(hotKeys, r.Key)
			case ProblemFinding:
				findingKeys = append(findingKeys, r.Key)
			}
		}
		found := map[ProblemRef]Problem{}
		if want[ProblemRule] {
			rules, err := storedRules(ctx, q, g)
			if err != nil {
				return err
			}
			mg, err := moduleGraph(ctx, q, g)
			if err != nil {
				return err
			}
			for _, r := range CheckRules(rules, mg, nil, 0) {
				for _, v := range r.Violations {
					found[ProblemRef{ProblemRule, v.Key}] = ruleProblem(r, v)
				}
			}
		}
		if want[ProblemCycle] {
			cycles, err := importCycles(ctx, q, g)
			if err != nil {
				return err
			}
			for _, c := range cycles {
				pr := Problem{ProblemRef: ProblemRef{ProblemCycle, CycleKey(c.Members)}, Found: true, Subjects: c.Members,
					Title: "import cycle among " + strings.Join(c.Members, ", ")}
				pr.Evidence, pr.Where = hopEvidence(c.Path)
				found[pr.ProblemRef] = pr
			}
		}
		if len(hotKeys) > 0 {
			rows, err := q.CodeHotspots(ctx, db.CodeHotspotsParams{GraphID: g.ID, MinComplexity: hotspotMinComplexity,
				Keys: hotKeys, MaxRows: int32(len(hotKeys))})
			if err != nil {
				return err
			}
			for _, h := range rows {
				found[ProblemRef{ProblemHotspot, h.Key}] = hotspotProblem(hotspotOf(h))
			}
		}
		unavailable := ""
		if len(findingKeys) > 0 {
			if err := memory.RequireRoleTx(ctx, q, p, g.scope.ID, memory.RoleWriter); err != nil {
				unavailable = "findings are visible to writers of " + g.scope.Path + " only"
			} else {
				rows, err := q.FindingsByKey(ctx, db.FindingsByKeyParams{ScopeID: g.scope.ID, Repo: g.Repo, Ref: g.Ref, Keys: findingKeys})
				if err != nil {
					return err
				}
				for _, f := range rows {
					if !f.Suppressed { // a suppressed finding is no longer reported
						pr := findingProblem(f)
						found[pr.ProblemRef] = pr
					}
				}
			}
		}
		for i, r := range refs {
			if pr, ok := found[r]; ok {
				out[i] = pr
			} else if r.Kind == ProblemFinding && unavailable != "" {
				out[i].Unavailable = unavailable
			}
		}
		return nil
	})
	return g, out, err
}

func ruleProblem(r RuleResult, v RuleViolation) Problem {
	pr := Problem{ProblemRef: ProblemRef{ProblemRule, v.Key}, Found: true, Reason: r.Reason}
	switch {
	case len(v.Members) > 0:
		pr.Title = fmt.Sprintf("%s: cycle among %s", r.Text, strings.Join(v.Members, ", "))
		pr.Subjects = v.Members
	case v.To != "":
		pr.Title = fmt.Sprintf("%s: %s -> %s", r.Text, v.From, v.To)
		pr.Subjects = []string{v.From, v.To}
	default:
		pr.Title = fmt.Sprintf("%s: %s", r.Text, v.From)
		pr.Subjects = []string{v.From}
	}
	pr.Evidence, pr.Where = hopEvidence(v.Path)
	if v.Why != "" {
		pr.Evidence = append(pr.Evidence, v.Why)
	}
	return pr
}

// hopEvidence is one fact per import, without its line, and where each is.
func hopEvidence(path []CycleHop) (facts, where []string) {
	for _, h := range path {
		facts = append(facts, fmt.Sprintf("%s: %s imports %s", h.File, h.From, h.To))
		where = append(where, fmt.Sprintf("%s:%d", h.File, h.Line))
	}
	return facts, where
}

func hotspotProblem(h Hotspot) Problem {
	pr := Problem{ProblemRef: ProblemRef{ProblemHotspot, h.Key}, Found: true, Subjects: []string{h.Key},
		Title: fmt.Sprintf("hotspot %s: complexity %d, its file changed in %d+ commits", h.Key, h.Complexity, h.Commits)}
	pr.Evidence = []string{fmt.Sprintf("complexity %d", h.Complexity), fmt.Sprintf("nesting %d", h.Nesting), "file " + h.File}
	if h.StartLine > 0 && h.EndLine >= h.StartLine {
		pr.Evidence = append(pr.Evidence, fmt.Sprintf("%d lines", h.EndLine-h.StartLine+1))
		pr.Where = []string{fmt.Sprintf("%s:%d-%d", h.File, h.StartLine, h.EndLine)}
	}
	return pr
}

func findingProblem(f db.CodeFinding) Problem {
	msg := f.Message
	if r := []rune(msg); len(r) > 120 {
		msg = string(r[:119]) + "…"
	}
	pr := Problem{ProblemRef: ProblemRef{ProblemFinding, FindingKey(f.Tool, f.Fingerprint)}, Found: true,
		Title: fmt.Sprintf("%s %s in %s: %s", f.Tool, f.RuleID, f.Path, msg)}
	pr.Evidence = []string{"rule " + f.RuleID + " (" + f.Tool + ")", "severity " + f.Severity, "category " + f.Category, "file " + f.Path}
	if f.NodeKey != nil && *f.NodeKey != "" {
		pr.Subjects = []string{*f.NodeKey}
		pr.Evidence = append(pr.Evidence, "in "+*f.NodeKey)
	} else {
		pr.Subjects = []string{f.Path}
	}
	pr.Where = []string{fmt.Sprintf("%s:%d", f.Path, f.StartLine)}
	return pr
}

// Locate maps file lines to the innermost declaration of ref's graph that
// contains them: the node a finding at that line is about. It returns ""
// for a line no declaration contains, or a file the graph does not have.
func (s *Service) Locate(ctx context.Context, p access.Caller, ref GraphRef, paths []string) (Graph, func(path string, line int) string, error) {
	type span struct {
		key        string
		start, end int
	}
	byFile := map[string][]span{}
	g, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		if len(paths) == 0 {
			return nil
		}
		rows, err := q.CodeNodesInFiles(ctx, db.CodeNodesInFilesParams{GraphID: g.ID, Paths: paths})
		if err != nil {
			return err
		}
		for _, n := range rows {
			switch n.Kind {
			case "file", "package", RuleKind, ChurnKind:
				continue
			}
			if n.StartLine == nil || n.EndLine == nil || *n.StartLine <= 0 {
				continue
			}
			byFile[n.FilePath] = append(byFile[n.FilePath], span{n.Key, int(*n.StartLine), int(*n.EndLine)})
		}
		return nil
	})
	locate := func(path string, line int) string {
		best, size := "", -1
		for _, sp := range byFile[path] {
			if line < sp.start || line > sp.end {
				continue
			}
			// The smallest span wins; equal spans by key, so the answer is
			// the same on every upload.
			if n := sp.end - sp.start; size < 0 || n < size || n == size && sp.key < best {
				best, size = sp.key, n
			}
		}
		return best
	}
	return g, locate, err
}
