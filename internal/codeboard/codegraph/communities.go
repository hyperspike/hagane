package codegraph

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// CommunityResolution is the modularity resolution used for code graphs.
const CommunityResolution = 1.0

// communitySeed fixes Leiden's visiting order, so a graph always gets the
// same partition.
const communitySeed = 0x636f6465626f6172 // "codeboar"

// refreshCommunities recomputes a graph's communities and writes the nodes
// whose community changed. It returns how many nodes it updated, and the
// structure it partitioned, for refreshLayout.
func refreshCommunities(ctx context.Context, q *db.Queries, graph uuid.UUID) (int64, structure, error) {
	nodes, err := q.CodeNodesForCommunities(ctx, graph)
	if err != nil {
		return 0, structure{}, err
	}
	edges, err := q.CodeEdgesForCommunities(ctx, graph)
	if err != nil {
		return 0, structure{}, err
	}
	// Dependency nodes get no community (dependencies.go).
	outside, err := outsideNodes(ctx, q, graph)
	if err != nil {
		return 0, structure{}, err
	}
	if len(outside) > 0 {
		edges = slices.DeleteFunc(edges, func(e db.CodeEdgesForCommunitiesRow) bool { return outside[e.Src] || outside[e.Dst] })
	}
	ids, comms := detectCommunities(nodes, edges)
	n, err := q.SetCodeNodeCommunities(ctx, db.SetCodeNodeCommunitiesParams{GraphID: graph, Ids: ids, Communities: comms})
	if err != nil {
		return 0, structure{}, fmt.Errorf("set communities: %w", err)
	}
	m, err := q.ClearCodeNodeCommunities(ctx, db.ClearCodeNodeCommunitiesParams{GraphID: graph, Keep: ids})
	if err != nil {
		return 0, structure{}, fmt.Errorf("clear communities: %w", err)
	}
	return n + m, newStructure(nodes, edges, ids, comms), nil
}

// structure is a graph's nodes with their communities (-1 for none) and
// its structural edges between node indexes, weighted by confidence.
type structure struct {
	ids         []uuid.UUID
	communities []int32
	src, dst    []int32
	weight      []float64
}

func newStructure(nodes []db.CodeNodesForCommunitiesRow, edges []db.CodeEdgesForCommunitiesRow, ids []uuid.UUID, comms []int32) structure {
	s := structure{ids: make([]uuid.UUID, len(nodes)), communities: make([]int32, len(nodes))}
	index := make(map[uuid.UUID]int32, len(nodes))
	for i, n := range nodes {
		s.ids[i], s.communities[i] = n.ID, -1
		index[n.ID] = int32(i)
	}
	for i, id := range ids {
		s.communities[index[id]] = comms[i]
	}
	for _, e := range edges {
		a, ok1 := index[e.Src]
		b, ok2 := index[e.Dst]
		if ok1 && ok2 && a != b {
			s.src, s.dst = append(s.src, a), append(s.dst, b)
			s.weight = append(s.weight, float64(max(e.Confidence, 1))/100)
		}
	}
	return s
}

// detectCommunities partitions the graph with Leiden, treating edges as
// undirected and weighting them by confidence, so heuristic edges bind
// less. Nodes without edges get no community. Community numbers are
// carried over from the previous assignment where possible (see
// stableCommunities); the rest are the smallest unused numbers.
func detectCommunities(nodes []db.CodeNodesForCommunitiesRow, edges []db.CodeEdgesForCommunitiesRow) ([]uuid.UUID, []int32) {
	index := make(map[uuid.UUID]int32, len(nodes))
	for i, n := range nodes {
		index[n.ID] = int32(i)
	}
	src := make([]int32, 0, len(edges))
	dst := make([]int32, 0, len(edges))
	w := make([]float64, 0, len(edges))
	for _, e := range edges {
		a, ok1 := index[e.Src]
		b, ok2 := index[e.Dst]
		if !ok1 || !ok2 || a == b {
			continue
		}
		src, dst, w = append(src, a), append(dst, b), append(w, float64(max(e.Confidence, 1))/100)
	}
	g := newWeightedGraph(len(nodes), src, dst, w)
	part := leiden(g, leidenOptions{Resolution: CommunityResolution, Seed: communitySeed})
	prev := make([]*int32, len(nodes))
	for i, n := range nodes {
		prev[i] = n.Community
	}
	numbers := stableCommunities(part, prev, g.k)
	var ids []uuid.UUID
	var comms []int32
	for i, n := range nodes {
		if g.k[i] == 0 {
			continue
		}
		ids, comms = append(ids, n.ID), append(comms, numbers[part[i]])
	}
	return ids, comms
}

// stableCommunities numbers the communities of part so that small changes
// to a graph keep most nodes' community numbers: each new community takes
// the old number it shares most nodes with, largest overlaps first, and
// the others take the smallest numbers not in use. Isolated nodes
// (strength 0) are ignored, and communities of only isolated nodes get -1.
// It returns the number for each community of part.
func stableCommunities(part []int32, prev []*int32, strength []float64) []int32 {
	ncomm := 0
	if len(part) > 0 {
		ncomm = int(slices.Max(part)) + 1
	}
	type pair struct{ c, old int32 }
	overlap := map[pair]int{}
	live := make([]bool, ncomm) // has a member with edges
	for i, c := range part {
		if strength[i] == 0 {
			continue
		}
		live[c] = true
		if prev[i] != nil {
			overlap[pair{c, *prev[i]}]++
		}
	}
	type match struct {
		pair
		n int
	}
	matches := make([]match, 0, len(overlap))
	for p, n := range overlap {
		matches = append(matches, match{p, n})
	}
	slices.SortFunc(matches, func(a, b match) int {
		return cmp.Or(cmp.Compare(b.n, a.n), cmp.Compare(a.c, b.c), cmp.Compare(a.old, b.old))
	})
	numbers := make([]int32, ncomm)
	assigned := make([]bool, ncomm)
	used := map[int32]bool{}
	for _, m := range matches {
		if assigned[m.c] || used[m.old] {
			continue
		}
		numbers[m.c], assigned[m.c], used[m.old] = m.old, true, true
	}
	next := int32(0)
	for c := range numbers {
		if assigned[c] {
			continue
		}
		if !live[c] {
			numbers[c] = -1
			continue
		}
		for used[next] {
			next++
		}
		numbers[c], used[next] = next, true
	}
	return numbers
}

// Community is one detected community of a graph.
type Community struct {
	ID int `json:"id"`
	// Label is generated without a model: the directory most of its ten
	// most-connected members live in, and the names of the top three.
	Label string `json:"label"`
	// Directory is where most of its nodes live, which in a community that
	// uses generated code can differ from the label's.
	Directory string `json:"directory"`
	Size      int64  `json:"size"`
	Files     int64  `json:"files"`
	// Top lists the keys of the most-connected members (files excluded).
	Top []string `json:"top"`
}

// LinkedCommunity is another community with edges to a given one.
type LinkedCommunity struct {
	ID    int    `json:"id"`
	Label string `json:"label"`
	Size  int64  `json:"size"`
	Edges int64  `json:"edges"`
}

// CommunityDetail is one community with its members and neighbours.
type CommunityDetail struct {
	Community Community         `json:"community"`
	Members   []NodeView        `json:"members"`
	Linked    []LinkedCommunity `json:"linked"`
	Capped    bool              `json:"capped,omitempty"`
}

const (
	communityTop   = 5
	communityHubs  = 10 // members whose directories name the label
	communityLabel = 3
	maxLinkedShown = 10
)

// Communities lists a graph's communities, largest first. It is empty until
// the graph worker has processed the graph (Graph.AnalyticsPending).
func (s *Service) Communities(ctx context.Context, p access.Caller, ref GraphRef, limit int) (Graph, []Community, error) {
	var out []Community
	g, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		var err error
		out, err = communitySummaries(ctx, q, g.ID, nil, clamp(limit, DefaultLimit, MaxLimit))
		return err
	})
	if out == nil {
		out = []Community{}
	}
	return g, out, err
}

// Community describes one community, chosen by number or as the community
// of a node: its most-connected members (up to limit) and the communities
// it has most edges to.
func (s *Service) Community(ctx context.Context, p access.Caller, ref GraphRef, id *int, node string, limit int) (Graph, CommunityDetail, error) {
	d := CommunityDetail{Members: []NodeView{}, Linked: []LinkedCommunity{}}
	g, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		var c int32
		switch {
		case id != nil && node != "":
			return invalidf("give a community or a node, not both")
		case id != nil:
			if *id < 0 || *id > math.MaxInt32 {
				return invalidf("community must be a number from 0 to %d", math.MaxInt32)
			}
			c = int32(*id)
		case node != "":
			n, err := resolveNode(ctx, q, g.ID, node)
			if err != nil {
				return err
			}
			if n.Community == nil {
				if g.AnalyticsPending {
					return invalidf("communities are still being computed for this graph; try again shortly")
				}
				return invalidf("%s has no edges, so it belongs to no community", n.Key)
			}
			c = *n.Community
		default:
			return invalidf("community or node is required")
		}
		sums, err := communitySummaries(ctx, q, g.ID, []int32{c}, 1)
		if err != nil {
			return err
		}
		if len(sums) == 0 {
			return access.ErrNotFound
		}
		d.Community = sums[0]
		limit = clamp(limit, DefaultLimit, MaxLimit)
		members, err := q.CodeCommunityMembers(ctx, db.CodeCommunityMembersParams{GraphID: g.ID, Community: c, MaxRows: maxRows(limit)})
		if err != nil {
			return err
		}
		for _, m := range members {
			d.Members = append(d.Members, nodeView(m, true))
		}
		d.Capped = int64(len(members)) < d.Community.Size
		links, err := q.CodeCommunityLinks(ctx, db.CodeCommunityLinksParams{GraphID: g.ID, Community: c, MaxRows: maxLinkedShown})
		if err != nil || len(links) == 0 {
			return err
		}
		others := make([]int32, len(links))
		for i, l := range links {
			others[i] = l.Community
		}
		linked, err := communitySummaries(ctx, q, g.ID, others, len(others))
		if err != nil {
			return err
		}
		byID := map[int]Community{}
		for _, o := range linked {
			byID[o.ID] = o
		}
		for _, l := range links {
			o := byID[int(l.Community)]
			d.Linked = append(d.Linked, LinkedCommunity{ID: int(l.Community), Label: o.Label, Size: o.Size, Edges: l.Edges})
		}
		return nil
	})
	return g, d, err
}

// communitySummaries summarises communities (only the given ones, if any),
// largest first.
func communitySummaries(ctx context.Context, q *db.Queries, graph uuid.UUID, only []int32, limit int) ([]Community, error) {
	if only == nil {
		only = []int32{}
	}
	rows, err := q.CodeCommunities(ctx, db.CodeCommunitiesParams{GraphID: graph, Communities: only, MaxRows: maxRows(limit)})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	ids := make([]int32, len(rows))
	for i, r := range rows {
		ids[i] = r.Community
	}
	tops, err := q.CodeCommunityTop(ctx, db.CodeCommunityTopParams{GraphID: graph, Communities: ids, Per: communityHubs})
	if err != nil {
		return nil, err
	}
	top := map[int32][]db.CodeCommunityTopRow{}
	for _, t := range tops {
		top[t.Community] = append(top[t.Community], t)
	}
	out := make([]Community, len(rows))
	for i, r := range rows {
		c := Community{ID: int(r.Community), Directory: r.Directory, Size: r.Size, Files: r.Files, Top: []string{}}
		var names, dirs []string
		for j, t := range top[r.Community] {
			if j < communityTop {
				c.Top = append(c.Top, t.Key)
			}
			if j < communityLabel && !slices.Contains(names, t.Name) {
				names = append(names, t.Name)
			}
			dirs = append(dirs, dirOf(t.FilePath))
		}
		c.Label = mostCommon(dirs, r.Directory)
		if len(names) > 0 {
			c.Label += ": " + strings.Join(names, ", ")
		}
		out[i] = c
	}
	return out, nil
}

func dirOf(file string) string {
	if i := strings.LastIndexByte(file, '/'); i > 0 {
		return file[:i]
	}
	return "."
}

// mostCommon is the most frequent string, the earliest on ties, or def
// when there are none.
func mostCommon(ss []string, def string) string {
	best, bestN := def, 0
	n := map[string]int{}
	for _, s := range ss {
		n[s]++
		if n[s] > bestN {
			best, bestN = s, n[s]
		}
	}
	return best
}
