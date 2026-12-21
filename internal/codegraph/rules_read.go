package codegraph

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/jackc/pgx/v5"

	"vouchersecurity.com/codeboard/internal/memory"
	"vouchersecurity.com/codeboard/internal/postgres/db"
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
	return mg, nil
}
