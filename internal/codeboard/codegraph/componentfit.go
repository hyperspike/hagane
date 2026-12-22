package codegraph

import (
	"cmp"
	"slices"
)

// Declared components against discovered communities
// (docs/roadmap/archify-gaps.md, section 2): a component whose code the
// community detection splits across many communities, or a community that
// spans several components, is worth a look. Either the declaration or
// the code's coupling is off.

// FileCommunity is how many of a file's nodes are in a community.
type FileCommunity struct {
	File      string
	Community int
	Nodes     int64
}

// ComponentSplit is a declared component whose nodes the communities
// scatter: no community holds half of them.
type ComponentSplit struct {
	Component   string  `json:"component"`
	Nodes       int64   `json:"nodes"`
	Communities int     `json:"communities"`
	Top         int     `json:"top_community"`
	TopShare    float64 `json:"top_share"`
}

// CommunitySpread is a discovered community whose nodes several declared
// components share.
type CommunitySpread struct {
	Community  int              `json:"community"`
	Label      string           `json:"label,omitempty"`
	Nodes      int64            `json:"nodes"`
	Components []ComponentShare `json:"components"`
}

// ComponentShare is a component's part of a community.
type ComponentShare struct {
	Component string  `json:"component"`
	Share     float64 `json:"share"`
}

// Thresholds: below them, a split or spread is noise.
const (
	fitMinNodes         = 10   // nodes a component or community needs
	fitSplitCommunities = 3    // communities a split component spans
	fitSplitShare       = 0.5  // a split component's largest community holds less
	fitSpreadShare      = 0.2  // the share a component needs to count in a spread
	fitMaxListed        = 5    // splits and spreads listed, worst first
	fitShareRound       = 100. // shares are rounded to hundredths
)

// CompareComponents maps each file's nodes to its module's declared
// component (the first component line matching it) and reports the
// components split across communities and the communities spread across
// components. Files of no component are left out. Both are nil without
// component declarations.
func CompareComponents(rules []Rule, g ModuleGraph, files []FileCommunity) ([]ComponentSplit, []CommunitySpread) {
	if !slices.ContainsFunc(rules, func(r Rule) bool { return r.Kind == RuleComponent && r.Error == "" }) {
		return nil, nil
	}
	c := declareComponents(newRuleEval(g), rules)
	byComponent := map[string]map[int]int64{}
	byCommunity := map[int]map[string]int64{}
	for _, f := range files {
		module := f.File
		if u, ok := g.Units[f.File]; ok {
			module = u
		}
		comp, ok := c.owner[module]
		if !ok {
			continue
		}
		if byComponent[comp] == nil {
			byComponent[comp] = map[int]int64{}
		}
		byComponent[comp][f.Community] += f.Nodes
		if byCommunity[f.Community] == nil {
			byCommunity[f.Community] = map[string]int64{}
		}
		byCommunity[f.Community][comp] += f.Nodes
	}
	round := func(x float64) float64 { return float64(int(x*fitShareRound+0.5)) / fitShareRound }

	var splits []ComponentSplit
	for comp, cs := range byComponent {
		var total, best int64
		top := 0
		for id, n := range cs {
			total += n
			if n > best || (n == best && id < top) {
				best, top = n, id
			}
		}
		share := float64(best) / float64(total)
		if total >= fitMinNodes && len(cs) >= fitSplitCommunities && share < fitSplitShare {
			splits = append(splits, ComponentSplit{Component: comp, Nodes: total, Communities: len(cs), Top: top, TopShare: round(share)})
		}
	}
	slices.SortFunc(splits, func(a, b ComponentSplit) int {
		return cmp.Or(cmp.Compare(a.TopShare, b.TopShare), cmp.Compare(b.Nodes, a.Nodes), cmp.Compare(a.Component, b.Component))
	})

	var spreads []CommunitySpread
	for id, cs := range byCommunity {
		var total int64
		for _, n := range cs {
			total += n
		}
		if total < fitMinNodes {
			continue
		}
		var shares []ComponentShare
		for comp, n := range cs {
			if s := float64(n) / float64(total); s >= fitSpreadShare {
				shares = append(shares, ComponentShare{Component: comp, Share: round(s)})
			}
		}
		if len(shares) < 2 {
			continue
		}
		slices.SortFunc(shares, func(a, b ComponentShare) int {
			return cmp.Or(cmp.Compare(b.Share, a.Share), cmp.Compare(a.Component, b.Component))
		})
		spreads = append(spreads, CommunitySpread{Community: id, Nodes: total, Components: shares})
	}
	// Most evenly shared first: the smaller the largest share, the less
	// the community belongs to one component.
	slices.SortFunc(spreads, func(a, b CommunitySpread) int {
		return cmp.Or(cmp.Compare(a.Components[0].Share, b.Components[0].Share), cmp.Compare(b.Nodes, a.Nodes), cmp.Compare(a.Community, b.Community))
	})
	return splits[:min(len(splits), fitMaxListed)], spreads[:min(len(spreads), fitMaxListed)]
}
