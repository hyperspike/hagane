package codegraph

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// RulesReport is graph_rules' answer: the head graph's rules, checked
// against it and, with a baseline, compared with the same rules checked
// against the baseline graph.
type RulesReport struct {
	Graph    Graph        `json:"graph"`
	Baseline *Graph       `json:"baseline,omitempty"`
	Summary  RuleSummary  `json:"summary"`
	Rules    []RuleResult `json:"rules"`
	// Unmapped lists the repository's modules no component declares, when
	// the rules declare components (Unmapped).
	Unmapped []string `json:"unmapped,omitempty"`
	// Warning is set when the graphs come from different extractor
	// versions, so some differences are the extractor's.
	Warning string `json:"warning,omitempty"`
}

// Rules checks the architecture rules in ref's RulesPath against its
// module graph. baseline, when set, names a branch of the same repository
// whose graph gives the violations that already exist ("main" for the
// default branch's); only violations it lacks count as new. limit bounds
// the violations listed per rule.
func (s *Service) Rules(ctx context.Context, p memory.Principal, ref GraphRef, baseline *string, limit int) (RulesReport, error) {
	var rep RulesReport
	limit = clamp(limit, DefaultLimit, MaxLimit)
	g, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		rules, err := storedRules(ctx, q, g)
		if err != nil {
			return err
		}
		mg, err := moduleGraph(ctx, q, g)
		if err != nil {
			return err
		}
		var keys map[string]bool
		if baseline != nil {
			bg, err := resolveGraph(ctx, q, GraphRef{Scope: ref.Scope, Repo: g.Repo, Ref: strings.TrimSpace(*baseline)})
			if err != nil {
				return err
			}
			rep.Baseline = &bg
			if bg.Extractor != g.Extractor {
				rep.Warning = "the graphs were extracted by different versions (" + bg.Extractor + " and " + g.Extractor +
					"); re-sync both branches if violations look wrongly new"
			}
			if bg.ID == g.ID {
				keys = ViolationKeys(rules, mg) // the same graph: nothing is new
			} else {
				bmg, err := moduleGraph(ctx, q, bg)
				if err != nil {
					return err
				}
				keys = ViolationKeys(rules, bmg)
			}
		}
		rep.Rules = CheckRules(rules, mg, keys, limit)
		rep.Unmapped = Unmapped(rules, mg)
		return nil
	})
	rep.Graph = g
	if rep.Rules == nil {
		rep.Rules = []RuleResult{}
	}
	rep.Summary = Summarize(rep.Rules)
	return rep, err
}

// storedRules reads the rule nodes the extractor recorded for RulesPath.
func storedRules(ctx context.Context, q *db.Queries, g Graph) ([]Rule, error) {
	rows, err := q.CodeNodesInFiles(ctx, db.CodeNodesInFilesParams{GraphID: g.ID, Paths: []string{RulesPath}})
	if err != nil {
		return nil, err
	}
	files := []File{{Path: RulesPath}}
	for _, n := range rows {
		if n.Kind != RuleKind || n.FilePath != RulesPath {
			continue
		}
		files[0].Nodes = append(files[0].Nodes, Node{Key: n.Key, Kind: n.Kind, StartLine: intOf(n.StartLine), Signature: deref(n.Signature)})
	}
	return RulesFromFiles(files), nil
}

// moduleGraph is ModuleGraphFromFiles over the stored graph.
func moduleGraph(ctx context.Context, q *db.Queries, g Graph) (ModuleGraph, error) {
	unit := map[string]string{}
	mg := ModuleGraph{Units: unit}
	pkgFiles, err := q.CodePackageFiles(ctx, g.ID)
	if err != nil {
		return mg, err
	}
	for _, r := range pkgFiles {
		unit[r.FileKey] = r.PackageKey
		mg.Modules = append(mg.Modules, r.PackageKey)
	}
	rows, err := q.CodeImportEdges(ctx, g.ID)
	if err != nil {
		return mg, err
	}
	for _, r := range rows {
		var a struct {
			Test     bool `json:"test"`
			Manifest bool `json:"manifest"`
		}
		if len(r.SrcAttrs) > 0 {
			_ = json.Unmarshal(r.SrcAttrs, &a)
		}
		if RuleSourceSkipped(r.SrcKey, deref(r.SrcLanguage), a.Manifest) {
			continue
		}
		from, to := r.SrcKey, r.DstKey
		if u, ok := unit[from]; ok {
			from = u
		}
		if u, ok := unit[to]; ok {
			to = u
		}
		mg.Edges = append(mg.Edges, ModuleEdge{From: from, To: to, File: r.OriginPath, Line: intOf(r.Line), Test: a.Test})
	}
	std, err := q.CodeStdImports(ctx, g.ID)
	if err != nil {
		return mg, err
	}
	for _, r := range std {
		eco, ok := StdEcosystems[r.Language]
		if !ok {
			continue
		}
		var a struct {
			Test bool `json:"test"`
			Std  any  `json:"std_imports"`
		}
		if json.Unmarshal(r.Attrs, &a) != nil {
			continue
		}
		from := r.Key
		if u, ok := unit[from]; ok {
			from = u
		}
		mg.Std = append(mg.Std, StdImportEdges(eco, from, r.FilePath, a.Test, a.Std)...)
	}
	cargo, err := q.CodeCargoPackages(ctx, g.ID)
	if err != nil {
		return mg, err
	}
	if len(cargo) > 0 {
		manifests := make(map[string]string, len(cargo))
		for _, c := range cargo {
			manifests[c.FilePath] = crateOfKey(c.Key)
		}
		mg.Crates = RustCrates(manifests, mg.moduleKeys())
	}
	return mg, nil
}

// NodeRule is an architecture rule that names a module. Status is the
// rule's over the whole graph; Involving counts its violations that
// involve the module, and Violations lists the first of them.
type NodeRule struct {
	Rule
	Status     string          `json:"status"`
	Involving  int             `json:"involving"`
	Violations []RuleViolation `json:"violations,omitempty"`
}

// maxNodeRuleViolations bounds the violations listed per rule on a node.
const maxNodeRuleViolations = 10

// nodeRules is the rules naming the module of the package or file key,
// for graph_node; nil when the graph has no rules or none names it.
func nodeRules(ctx context.Context, q *db.Queries, g Graph, key string) ([]NodeRule, error) {
	rules, err := storedRules(ctx, q, g)
	if err != nil || len(rules) == 0 {
		return nil, err
	}
	mg, err := moduleGraph(ctx, q, g)
	if err != nil {
		return nil, err
	}
	return RulesForModule(rules, mg, key), nil
}

// RulesForModule picks, from rules checked against g, those that name the
// module key (or, for a file in a package, that package) or that it
// violates (an allow rule names only the modules allowed), each with the
// violations that involve it: as an end, a cycle member or a hop. A
// depends rule names components, so it counts when the module is in one
// of them.
func RulesForModule(rules []Rule, g ModuleGraph, key string) []NodeRule {
	if u, ok := g.Units[key]; ok {
		key = u
	}
	ev := newRuleEval(g)
	components := map[string]bool{}
	for _, r := range rules {
		if r.Kind == RuleComponent && ev.matchAny(r.From, key) {
			components[r.Name] = true
		}
	}
	names := func(r Rule) bool {
		if r.Kind == RuleDepends {
			return slices.ContainsFunc(append(slices.Clone(r.From), r.To...), func(c string) bool { return components[c] })
		}
		return ev.matchAny(r.From, key) || ev.matchAny(r.To, key)
	}
	var out []NodeRule
	for _, r := range CheckRules(rules, g, nil, 0) {
		if r.Error != "" {
			continue
		}
		nr := NodeRule{Rule: r.Rule, Status: r.Status}
		for _, v := range r.Violations {
			if !involves(v, key) {
				continue
			}
			if nr.Involving++; len(nr.Violations) < maxNodeRuleViolations {
				nr.Violations = append(nr.Violations, v)
			}
		}
		if nr.Involving > 0 || names(r.Rule) {
			out = append(out, nr)
		}
	}
	return out
}

func involves(v RuleViolation, key string) bool {
	if v.From == key || v.To == key || slices.Contains(v.Members, key) {
		return true
	}
	return slices.ContainsFunc(v.Path, func(h CycleHop) bool { return h.From == key || h.To == key })
}

// rulesBaseline is the module graph of graph id before an ingest that
// replaces paths, or nil when no rules can apply after it: the graph has
// no rule nodes and the ingest does not write the rules file.
func rulesBaseline(ctx context.Context, q *db.Queries, id uuid.UUID, paths []string) (*ModuleGraph, error) {
	g := Graph{ID: id}
	if !slices.Contains(paths, RulesPath) {
		rules, err := storedRules(ctx, q, g)
		if err != nil || len(rules) == 0 {
			return nil, err
		}
	}
	mg, err := moduleGraph(ctx, q, g)
	if err != nil {
		return nil, err
	}
	return &mg, nil
}

// rulesIntroduced checks the graph's rules, after an ingest, against its
// module graph then and before (RuleChanges), and returns the violations
// introduced, at most maxRulesIntroduced.
func rulesIntroduced(ctx context.Context, q *db.Queries, id uuid.UUID, before ModuleGraph) ([]DiffViolation, error) {
	g := Graph{ID: id}
	rules, err := storedRules(ctx, q, g)
	if err != nil || len(rules) == 0 {
		return nil, err
	}
	after, err := moduleGraph(ctx, q, g)
	if err != nil {
		return nil, err
	}
	in, _ := RuleChanges(rules, before, after)
	if len(in) > maxRulesIntroduced {
		in = in[:maxRulesIntroduced]
	}
	return in, nil
}

// maxRulesIntroduced bounds the violations an ingest reports.
const maxRulesIntroduced = 20
