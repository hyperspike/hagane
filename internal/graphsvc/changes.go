package graphsvc

import (
	"context"
	"errors"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/server"
)

// The reads about change: two branches compared, a change's impact, and a
// branch's architecture rules.

// Compare is what p.Head's graph changes against p.Base's.
func (s *Service) Compare(ctx context.Context, r server.GraphRepo, p api.CompareGraphBranchesParams) (api.GraphCompare, error) {
	c, repo, err := caller(r)
	if err != nil {
		return api.GraphCompare{}, err
	}
	d, err := s.graph.Diff(ctx, c, repo, p.Base, p.Head, p.Limit)
	if errors.Is(err, codegraph.ErrNoGraph) {
		return api.GraphCompare{}, s.missing(ctx, r, p.Base, p.Head)
	}
	if err != nil {
		return api.GraphCompare{}, mapErr(err)
	}
	out := api.GraphCompare{BaseRef: d.Base.Ref, BaseCommitId: d.Base.HeadCommit, HeadRef: d.Head.Ref,
		HeadCommitId: d.Head.HeadCommit, Warning: d.Warning, Files: make([]api.GraphFileChange, 0, len(d.Files)),
		NodeChanges: make([]api.GraphNodeChange, 0, len(d.NodeChanges)),
		EdgeChanges: make([]api.GraphEdgeChange, 0, len(d.EdgeChanges)), Capped: d.Capped}
	out.Nodes.Added, out.Nodes.Removed, out.Nodes.Changed = d.Nodes.Added, d.Nodes.Removed, d.Nodes.Changed
	out.Edges.Added, out.Edges.Removed = d.Edges.Added, d.Edges.Removed
	out.Edges.RewiredAdded, out.Edges.RewiredRemoved = d.Edges.RewiredAdded, d.Edges.RewiredRemoved
	for _, f := range d.Files {
		out.Files = append(out.Files, api.GraphFileChange{File: f.File, Added: f.Added, Removed: f.Removed, Changed: f.Changed})
	}
	for _, n := range d.NodeChanges {
		out.NodeChanges = append(out.NodeChanges, api.GraphNodeChange{Change: n.Change, Key: n.Key, Kind: n.Kind, File: n.File,
			OldSignature: n.OldSignature, NewSignature: n.NewSignature, Fields: n.Fields})
	}
	for _, e := range d.EdgeChanges {
		out.EdgeChanges = append(out.EdgeChanges, api.GraphEdgeChange{Change: e.Change, Src: e.Src, EdgeKind: e.Kind, Dst: e.Dst,
			Provenance: e.Provenance, File: e.File, Line: e.Line, Rewired: e.Rewired})
	}
	if d.Rules != nil {
		out.Rules = rulesChange(*d.Rules)
	}
	return out, nil
}

// missing names the branch of base and head that has no graph: Diff
// doesn't say which.
func (s *Service) missing(ctx context.Context, r server.GraphRepo, base, head string) error {
	b, err := s.Branches(ctx, r)
	if err != nil {
		return err
	}
	for _, g := range b.Branches {
		if g.Ref == base {
			return &server.NoGraphError{Branch: head}
		}
	}
	return &server.NoGraphError{Branch: base}
}

// BranchImpact is what a change does to p.Base's graph.
func (s *Service) BranchImpact(ctx context.Context, r server.GraphRepo, p api.GetGraphImpactParams) (api.GraphImpact, error) {
	c, repo, err := caller(r)
	if err != nil {
		return api.GraphImpact{}, err
	}
	im, err := s.graph.Impact(ctx, c, codegraph.ImpactInput{RepoID: repo, Base: p.Base, Head: p.Head, Files: p.File, Depth: p.Depth})
	if err != nil {
		return api.GraphImpact{}, mapErr(err)
	}
	return impact(im), nil
}

// Rules checks the branch's architecture rules.
func (s *Service) Rules(ctx context.Context, r server.GraphRepo, p api.CheckGraphRulesParams) (api.GraphRules, error) {
	c, err := read(r, p.Ref, "")
	if err != nil {
		return api.GraphRules{}, err
	}
	var baseline *string
	if p.Baseline != "" {
		baseline = &p.Baseline
	}
	rep, err := s.graph.Rules(ctx, c.Caller, c.ref, baseline, p.Limit)
	if errors.Is(err, codegraph.ErrNoGraph) && baseline != nil {
		return api.GraphRules{}, s.missing(ctx, r, p.Ref, p.Baseline)
	}
	if err != nil {
		return api.GraphRules{}, mapErr(err)
	}
	out := api.GraphRules{Ref: rep.Graph.Ref, CommitId: rep.Graph.HeadCommit, Rules: make([]api.GraphRuleResult, 0, len(rep.Rules)),
		Unmapped: rep.Unmapped, Warning: rep.Warning}
	if out.Unmapped == nil {
		out.Unmapped = []string{}
	}
	if rep.Baseline != nil {
		out.BaselineRef = rep.Baseline.Ref
	}
	sm := rep.Summary
	out.Summary.Rules, out.Summary.Holds, out.Summary.Violated, out.Summary.Invalid, out.Summary.NewViolations =
		sm.Rules, sm.Holds, sm.Violated, sm.Invalid, sm.New
	for _, rr := range rep.Rules {
		res := api.GraphRuleResult{Line: max(rr.Line, 1), Text: rr.Text, Kind: rr.Kind, Name: rr.Name, Reason: rr.Reason,
			Status: api.GraphRuleResultStatus(rr.Status), Error: rr.Error, Total: rr.Total, New: rr.New,
			Violations: make([]api.GraphRuleViolation, 0, len(rr.Violations))}
		for _, v := range rr.Violations {
			res.Violations = append(res.Violations, violation(v))
		}
		out.Rules = append(out.Rules, res)
	}
	return out, nil
}

func violation(v codegraph.RuleViolation) api.GraphRuleViolation {
	out := api.GraphRuleViolation{Key: v.Key, From: v.From, To: v.To, Members: v.Members, Why: v.Why, InBaseline: v.InBaseline,
		Path: make([]api.GraphCycleHop, 0, len(v.Path))}
	for _, h := range v.Path {
		out.Path = append(out.Path, api.GraphCycleHop{From: h.From, To: h.To, File: h.File, Line: h.Line})
	}
	return out
}

func rulesChange(d codegraph.RulesDiff) api.GraphRulesChange {
	out := api.GraphRulesChange{Introduced: make([]api.GraphRuleViolation, 0, len(d.Introduced)),
		Fixed: make([]api.GraphRuleViolation, 0, len(d.Fixed))}
	for _, v := range d.Introduced {
		x := violation(v.RuleViolation)
		x.Rule, x.Line = v.Rule, v.Line
		out.Introduced = append(out.Introduced, x)
	}
	for _, v := range d.Fixed {
		x := violation(v.RuleViolation)
		x.Rule, x.Line = v.Rule, v.Line
		out.Fixed = append(out.Fixed, x)
	}
	return out
}
