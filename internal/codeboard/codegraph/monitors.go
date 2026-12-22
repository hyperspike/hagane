package codegraph

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Monitors: alerts, recording rules and dashboard panels reach code only
// through metrics. Code `defines` a metric node; a rule or panel
// `references` it; a recording rule also `defines` the series it records,
// which other rules reference. Neither direction is a dependency chain,
// so graph_affected and graph_impact follow it on purpose:
//
//   - From a metric or a monitor, metricSources finds the code defining
//     the metrics it watches, through recording rules, so the tests that
//     exercise that code are its tests.
//   - From code, monitorsOf finds the monitors on the metrics it records:
//     those it defines, or reaches within monitorHops dependency hops
//     (a route through its middleware to the field holding the counter).
//
// See docs/decisions/code-graph-monitors.md.

// MetricNodeKind is the kind of metric nodes (extract.MetricKind).
const MetricNodeKind = "metric"

// monitorKinds rank the nodes that watch metrics: alerts first.
var monitorKinds = map[string]int{"alert": 0, "recording_rule": 1, "panel": 2}

const (
	// monitorHops is how many dependency hops from code a metric's
	// definition may be: a route, its middleware, the field.
	monitorHops = 3
	// maxMonitorFrontier bounds the nodes each hop expands.
	maxMonitorFrontier = 2000
	// maxRuleChain bounds recording rules followed through each other.
	maxRuleChain = 4
	// maxMonitors bounds the monitors and metric sources listed.
	maxMonitors = 50
)

// Monitor is an alert, recording rule or panel on metrics a node records.
type Monitor struct {
	NodeView
	// Metrics are the metric keys it watches that the node records,
	// directly or through recording rules.
	Metrics []string `json:"metrics"`
}

// metricSources are the metrics n is or watches, following recording
// rules back to the series they read, and the nodes defining them other
// than recording rules. ids holds both, for reachTests.
func metricSources(ctx context.Context, q *db.Queries, graph uuid.UUID, n db.CodeNode) (ids []uuid.UUID, sources []NodeView, err error) {
	if n.Kind != MetricNodeKind {
		if _, ok := monitorKinds[n.Kind]; !ok {
			return nil, nil, nil
		}
	}
	seen := map[uuid.UUID]bool{n.ID: true}
	var metrics, watchers []uuid.UUID
	if n.Kind == MetricNodeKind {
		metrics = []uuid.UUID{n.ID}
	} else {
		watchers = []uuid.UUID{n.ID}
	}
	var defs []uuid.UUID
	for range maxRuleChain {
		if len(watchers) > 0 {
			es, err := q.CodeMonitorEdgesFrom(ctx, db.CodeMonitorEdgesFromParams{GraphID: graph, Ids: watchers, Kinds: []string{"references"}})
			if err != nil {
				return nil, nil, err
			}
			watchers = watchers[:0]
			for _, e := range es {
				if e.NodeKind == MetricNodeKind && !seen[e.Dst] {
					seen[e.Dst] = true
					metrics = append(metrics, e.Dst)
				}
			}
		}
		if len(metrics) == 0 {
			break
		}
		ids = append(ids, metrics...)
		es, err := q.CodeMonitorEdgesTo(ctx, db.CodeMonitorEdgesToParams{GraphID: graph, Ids: metrics, Kinds: []string{"defines"}})
		if err != nil {
			return nil, nil, err
		}
		metrics = metrics[:0]
		for _, e := range es {
			if seen[e.Src] {
				continue
			}
			seen[e.Src] = true
			if e.NodeKind == "recording_rule" {
				watchers = append(watchers, e.Src)
			} else {
				defs = append(defs, e.Src)
			}
		}
	}
	ids = append(ids, defs...)
	rows, err := q.CodeNodesByID(ctx, defs)
	if err != nil {
		return nil, nil, err
	}
	for _, r := range rows {
		sources = append(sources, nodeView(r, true))
	}
	slices.SortFunc(sources, func(a, b NodeView) int { return strings.Compare(a.Key, b.Key) })
	return ids, sources[:min(len(sources), maxMonitors)], nil
}

// monitorsOf lists the monitors on the metrics seeds record: metrics they
// are or define, or that what they depend on defines within monitorHops
// hops, and the series recording rules derive from those.
func monitorsOf(ctx context.Context, q *db.Queries, graph uuid.UUID, seeds []uuid.UUID) ([]Monitor, error) {
	recorded := map[uuid.UUID]bool{} // metric -> recorded by the seeds
	seen := make(map[uuid.UUID]bool, len(seeds))
	frontier := make([]uuid.UUID, 0, len(seeds))
	for _, id := range seeds {
		if !seen[id] {
			seen[id] = true
			frontier = append(frontier, id)
		}
	}
	// Seeds that are metrics themselves.
	own, err := q.CodeNodesByID(ctx, frontier)
	if err != nil {
		return nil, err
	}
	for _, r := range own {
		if r.Kind == MetricNodeKind {
			recorded[r.ID] = true
		}
	}
	walk := append(slices.Clone(DependencyKinds), "defines")
	for hop := 0; hop <= monitorHops && len(frontier) > 0; hop++ {
		kinds := walk
		if hop == monitorHops {
			kinds = []string{"defines"}
		}
		es, err := q.CodeMonitorEdgesFrom(ctx, db.CodeMonitorEdgesFromParams{GraphID: graph, Ids: frontier[:min(len(frontier), maxMonitorFrontier)], Kinds: kinds})
		if err != nil {
			return nil, err
		}
		frontier = frontier[:0]
		for _, e := range es {
			if e.NodeKind == MetricNodeKind {
				// Defining a metric records it; so does a test asserting on
				// it (a reference), which runs the code that does.
				recorded[e.Dst] = true
				continue
			}
			if _, mon := monitorKinds[e.NodeKind]; mon || seen[e.Dst] {
				continue
			}
			seen[e.Dst] = true
			frontier = append(frontier, e.Dst)
		}
	}
	if len(recorded) == 0 {
		return nil, nil
	}
	// The monitors on those metrics, through recording rules: a rule
	// recording a series from one of them makes the series recorded too.
	via := map[uuid.UUID]map[uuid.UUID]bool{} // monitor -> metrics it watches
	origin := map[uuid.UUID]map[uuid.UUID]bool{}
	metrics := make([]uuid.UUID, 0, len(recorded))
	for id := range recorded {
		metrics = append(metrics, id)
		origin[id] = map[uuid.UUID]bool{id: true}
	}
	for range maxRuleChain {
		if len(metrics) == 0 {
			break
		}
		es, err := q.CodeMonitorEdgesTo(ctx, db.CodeMonitorEdgesToParams{GraphID: graph, Ids: metrics, Kinds: []string{"references"}})
		if err != nil {
			return nil, err
		}
		var rules []uuid.UUID
		for _, e := range es {
			if _, mon := monitorKinds[e.NodeKind]; !mon {
				continue
			}
			if via[e.Src] == nil {
				via[e.Src] = map[uuid.UUID]bool{}
				if e.NodeKind == "recording_rule" {
					rules = append(rules, e.Src)
				}
			}
			for m := range origin[e.Dst] {
				via[e.Src][m] = true
			}
		}
		metrics = metrics[:0]
		if len(rules) == 0 {
			break
		}
		ds, err := q.CodeMonitorEdgesFrom(ctx, db.CodeMonitorEdgesFromParams{GraphID: graph, Ids: rules, Kinds: []string{"defines"}})
		if err != nil {
			return nil, err
		}
		for _, d := range ds {
			if d.NodeKind != MetricNodeKind || origin[d.Dst] != nil {
				continue
			}
			origin[d.Dst] = via[d.Src]
			metrics = append(metrics, d.Dst)
		}
	}
	ids := make([]uuid.UUID, 0, len(via))
	for id := range via {
		ids = append(ids, id)
	}
	var keyIDs []uuid.UUID
	for _, ms := range via {
		for m := range ms {
			keyIDs = append(keyIDs, m)
		}
	}
	rows, err := q.CodeNodesByID(ctx, append(ids, keyIDs...))
	if err != nil {
		return nil, err
	}
	key := make(map[uuid.UUID]string, len(rows))
	for _, r := range rows {
		key[r.ID] = r.Key
	}
	var out []Monitor
	for _, r := range rows {
		ms, ok := via[r.ID]
		if !ok {
			continue
		}
		m := Monitor{NodeView: nodeView(r, true)}
		for id := range ms {
			m.Metrics = append(m.Metrics, key[id])
		}
		slices.Sort(m.Metrics)
		m.Metrics = slices.Compact(m.Metrics)
		out = append(out, m)
	}
	slices.SortFunc(out, func(a, b Monitor) int {
		return cmp.Or(cmp.Compare(monitorKinds[a.Kind], monitorKinds[b.Kind]), strings.Compare(a.Key, b.Key))
	})
	return out[:min(len(out), maxMonitors)], nil
}
