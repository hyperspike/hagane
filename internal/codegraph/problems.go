package codegraph

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"vouchersecurity.com/codeboard/internal/memory"
	"vouchersecurity.com/codeboard/internal/postgres/db"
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
)

// ProblemKinds lists the kinds, for validation and descriptions.
var ProblemKinds = []string{ProblemRule, ProblemCycle, ProblemHotspot}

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
}

// Problems looks up problems in ref's graph. Each kind is computed once
// per call, however many problems of it are asked for. A problem the
// graph does not have comes back with Found false.
func (s *Service) Problems(ctx context.Context, p memory.Principal, ref GraphRef, refs []ProblemRef) (Graph, []Problem, error) {
	out := make([]Problem, len(refs))
	for i, r := range refs {
		out[i].ProblemRef = r
	}
	g, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		want := map[string]bool{}
		var hotKeys []string
		for _, r := range refs {
			want[r.Kind] = true
			if r.Kind == ProblemHotspot {
				hotKeys = append(hotKeys, r.Key)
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
		for i, r := range refs {
			if pr, ok := found[r]; ok {
				out[i] = pr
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
