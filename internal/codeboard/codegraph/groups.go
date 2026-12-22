package codegraph

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Groups (docs/decisions/code-graph-groups.md) are hyperedges: one node
// standing for a relation among three or more nodes, with a MemberKind
// edge to each member. Clients write two kinds:
//
//   - FlowKind, in FlowPath: an endpoint (rpc, operation or route) with
//     its handlers, its callers outside tests and the middleware of the
//     routes serving it: one request path across languages.
//   - ChangeSetKind, in HistoryPath: three or more files the history shows
//     changing together, each pair of them a change pair.
//
// A member is not a dependent and membership is not structure: MemberKind
// is not in DependencyKinds, and degree, communities, hub scores,
// surprising connections, graph diffs and mixed paths leave it out.
const (
	MemberKind    = "member"
	FlowKind      = "flow"
	ChangeSetKind = "change_set"
	FlowPath      = ".codeboard/flows"
	maxGroups     = 20
	maxMembers    = 60
)

// GroupKinds are the node kinds that stand for groups.
var GroupKinds = []string{FlowKind, ChangeSetKind}

// Group is a hyperedge a node or change takes part in.
type Group struct {
	Key  string `json:"key"`
	Kind string `json:"kind"`
	Name string `json:"name"`
	// Members are the group's nodes, with their role in it: endpoint,
	// handler, caller or middleware in a flow, file in a change set.
	Members []GroupMember `json:"members"`
	// Untouched lists a change set's files that the change leaves alone
	// (graph_impact only).
	Untouched []string `json:"untouched,omitempty"`
	Capped    bool     `json:"members_capped,omitempty"`
}

// GroupMember is one member of a group.
type GroupMember struct {
	Key  string `json:"key"`
	Kind string `json:"kind"`
	File string `json:"file"`
	Role string `json:"role"`
}

func isGroupKind(kind string) bool { return slices.Contains(GroupKinds, kind) }

// groupsOf lists the groups whose members include a node of ids or the
// file node of a path in files. With touched (graph_impact), a change
// set lists the files touched leaves alone, and only change sets with such
// files, and flows, are kept.
func groupsOf(ctx context.Context, q *db.Queries, graph uuid.UUID, ids []uuid.UUID, files []string, touched map[string]bool) ([]Group, error) {
	if len(ids) == 0 && len(files) == 0 {
		return []Group{}, nil
	}
	rows, err := q.CodeGroupsOf(ctx, db.CodeGroupsOfParams{GraphID: graph, Ids: nonNilSlice(ids), Paths: nonNilSlice(files), MaxRows: maxGroups})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return []Group{}, nil
	}
	gids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		gids[i] = r.ID
	}
	members, err := q.CodeGroupMembers(ctx, db.CodeGroupMembersParams{GraphID: graph, Groups: gids})
	if err != nil {
		return nil, err
	}
	byGroup := map[uuid.UUID][]db.CodeGroupMembersRow{}
	for _, m := range members {
		byGroup[m.GroupID] = append(byGroup[m.GroupID], m)
	}
	out := []Group{}
	for _, r := range rows {
		roles := memberRoles(r.Kind, r.Attrs)
		g := Group{Key: r.Key, Kind: r.Kind, Name: r.Name, Members: []GroupMember{}}
		for _, m := range byGroup[r.ID] {
			if len(g.Members) == maxMembers {
				g.Capped = true
				break
			}
			g.Members = append(g.Members, GroupMember{Key: m.Key, Kind: m.Kind, File: m.FilePath, Role: roles(m.Key)})
			if touched != nil && r.Kind == ChangeSetKind && !touched[m.FilePath] {
				g.Untouched = append(g.Untouched, m.FilePath)
			}
		}
		if touched != nil && r.Kind == ChangeSetKind && len(g.Untouched) == 0 {
			continue
		}
		slices.SortStableFunc(g.Members, func(a, b GroupMember) int { return strings.Compare(roleOrder(a.Role), roleOrder(b.Role)) })
		out = append(out, g)
	}
	return out, nil
}

// memberRoles reads a flow's roles from its attributes (edges carry none):
// the endpoint, handlers and middleware are named, and the rest are
// callers.
func memberRoles(kind string, attrs []byte) func(key string) string {
	if kind != FlowKind {
		return func(string) string { return "file" }
	}
	var a struct {
		Endpoint   string   `json:"endpoint"`
		Handlers   []string `json:"handlers"`
		Middleware []string `json:"middleware"`
	}
	_ = json.Unmarshal(attrs, &a)
	return func(key string) string {
		switch {
		case key == a.Endpoint:
			return "endpoint"
		case slices.Contains(a.Handlers, key):
			return "handler"
		case slices.Contains(a.Middleware, key):
			return "middleware"
		}
		return "caller"
	}
}

// roleOrder lists a flow from its callers to its handler.
func roleOrder(role string) string {
	switch role {
	case "caller":
		return "0"
	case "endpoint":
		return "1"
	case "middleware":
		return "2"
	case "handler":
		return "3"
	}
	return "4"
}

func countKind(gs []Group, kind string) int {
	n := 0
	for _, g := range gs {
		if g.Kind == kind {
			n++
		}
	}
	return n
}
