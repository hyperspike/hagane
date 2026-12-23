package graphsvc

import (
	"context"
	"time"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/server"
)

// The reads of the dependency graphs (S5, §3.1): what upgrading a
// dependency touches, and the advisories affecting a branch's dependency
// versions. Both read the reference tier the reference worker fetches.

// UpgradeImpact is what moving p.Dependency to p.To touches in the branch.
func (s *Service) UpgradeImpact(ctx context.Context, r server.GraphRepo, p api.GetGraphUpgradeImpactParams) (api.GraphUpgradeImpact, error) {
	c, err := read(r, p.Ref, "")
	if err != nil {
		return api.GraphUpgradeImpact{}, err
	}
	g, up, err := s.graph.UpgradeImpact(ctx, c.Caller, c.ref, codegraph.UpgradeInput{Dependency: p.Dependency, To: p.To, From: p.From})
	if err != nil {
		return api.GraphUpgradeImpact{}, mapErr(err)
	}
	out := api.GraphUpgradeImpact{Ref: g.Ref, CommitId: g.HeadCommit, Dependency: up.Dependency, From: up.From, To: up.To,
		Pending: up.Pending, Note: up.Note, Truncated: up.Truncated, Targets: make([]api.GraphUpgradeTarget, 0, len(up.Targets)),
		ApiChanges: make([]api.GraphAPIChange, 0, len(up.API)),
		Counts: api.GraphUpgradeCounts{Removed: up.Counts.Removed, Changed: up.Counts.Changed, Unchanged: up.Counts.Unchanged,
			Unknown: up.Counts.Unknown, Uses: up.Counts.Uses, UsesOfRemoved: up.Counts.BrokenUses,
			UsesOfChanged: up.Counts.ChangedUses, FilesAffected: up.Counts.Files, ApiAdded: up.Counts.APIAdded,
			ApiRemoved: up.Counts.APIRemoved, ApiChanged: up.Counts.APIChanged}}
	if out.From == nil {
		out.From = []string{}
	}
	for _, t := range up.Targets {
		at := api.GraphUpgradeTarget{Target: t.Target, Change: api.GraphUpgradeTargetChange(t.Change), Kind: t.Kind,
			Before: t.Before, After: t.After, FromVersion: t.From, Uses: make([]api.GraphUpgradeUse, 0, len(t.Uses))}
		for _, u := range t.Uses {
			at.Uses = append(at.Uses, api.GraphUpgradeUse{EdgeKind: u.Kind, Line: u.Line, Node: node(u.Node)})
		}
		out.Targets = append(out.Targets, at)
	}
	for _, a := range up.API {
		out.ApiChanges = append(out.ApiChanges, api.GraphAPIChange{Key: a.Key, Kind: a.Kind,
			Change: api.GraphAPIChangeChange(a.Change), Before: a.Before, After: a.After})
	}
	return out, nil
}

// Advisories are the advisories affecting the branch's dependency versions.
func (s *Service) Advisories(ctx context.Context, r server.GraphRepo, p api.ListGraphAdvisoriesParams) (api.GraphAdvisories, error) {
	c, err := read(r, p.Ref, "")
	if err != nil {
		return api.GraphAdvisories{}, err
	}
	g, rep, err := s.graph.Advisories(ctx, c.Caller, c.ref, codegraph.AdvisoryInput{Advisory: p.Advisory,
		Dependency: p.Dependency, MinLevel: string(p.MinLevel), Limit: p.Limit})
	if err != nil {
		return api.GraphAdvisories{}, mapErr(err)
	}
	out := api.GraphAdvisories{Ref: g.Ref, CommitId: g.HeadCommit, DependenciesChecked: rep.Dependencies, Note: rep.Note,
		Truncated: rep.Truncated, Matches: make([]api.GraphAdvisoryMatch, 0, len(rep.Matches)),
		AdvisoriesImported: map[string]time.Time{}}
	for eco, at := range rep.Sources {
		if t, err := time.Parse(time.RFC3339, at); err == nil {
			out.AdvisoriesImported[eco] = t
		}
	}
	for _, m := range rep.Matches {
		am := api.GraphAdvisoryMatch{Advisory: m.Advisory, Aliases: m.Aliases, Summary: m.Summary, Severity: m.Severity,
			Scores: m.Scores, Url: m.URL, Dependency: m.Dep, Version: m.Version, VersionFrom: m.VersionFrom, Fixed: m.Fixed,
			Level: api.GraphAdvisoryMatchLevel(m.Level), WhyNotFurther: m.Why, Imports: m.Imports, Uses: m.Uses,
			VulnerableSymbols: m.Symbols, Unparsed: m.Unparsed, Pending: m.Pending}
		for _, x := range m.Reach {
			am.ReachingUses = append(am.ReachingUses, api.GraphAdvisoryReach{Node: x.Node, NodeKind: x.Kind, File: x.File,
				Line: x.Line, ResolvesTo: x.Target, Direct: x.Direct})
		}
		for _, h := range m.Via {
			am.Via = append(am.Via, api.GraphAdvisoryHop{Dependency: h.Dependency, Provenance: h.Provenance})
		}
		out.Matches = append(out.Matches, am)
	}
	if len(rep.Usage) > 0 {
		out.Usage = make(map[string]api.GraphDependencyUsage, len(rep.Usage))
		for k, u := range rep.Usage {
			out.Usage[k] = api.GraphDependencyUsage{Imports: sites(u.Imports), Uses: sites(u.Uses)}
		}
	}
	return out, nil
}

func sites(ss []codegraph.AdvisorySite) []api.GraphAdvisorySite {
	out := make([]api.GraphAdvisorySite, 0, len(ss))
	for _, s := range ss {
		out = append(out, api.GraphAdvisorySite{Node: s.Node, NodeKind: s.Kind, File: s.File, Line: s.Line, Use: s.Use,
			Target: s.Target, Version: s.Version, ResolvesTo: s.Resolved})
	}
	return out
}
