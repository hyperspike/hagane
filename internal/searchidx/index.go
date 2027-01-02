package searchidx

import (
	"cmp"
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/search"
	pb "github.com/hyperspike/hagane/internal/searchidx/gen/searchindex/v1"
	"github.com/hyperspike/hagane/internal/searchidx/gen/searchindex/v1/searchindexv1connect"
	"github.com/hyperspike/hagane/internal/store/db"
)

const (
	// attempt is how long one node has to answer before another replica
	// is asked.
	attempt = 1500 * time.Millisecond
	// shun is how long a node that failed is asked last.
	shun = 5 * time.Second
)

// Index searches every shard, wherever it's held (search.IssueIndex).
type Index struct {
	local *Node
	http  *http.Client
	// scheme is http:// or https://, settled here: a transport fills in
	// its own TLSClientConfig once used, so that doesn't say.
	scheme string
	// placement is who held what when the node last looked.
	placement atomic.Pointer[map[int][]db.SearchPlacementRow]

	mu      sync.Mutex
	failed  map[string]time.Time // by address
	clients map[string]searchindexv1connect.SearchNodeClient
}

var _ search.IssueIndex = (*Index)(nil)

func newIndex(local *Node, c *tls.Config) *Index {
	scheme := "http://"
	if c != nil {
		scheme = "https://"
	}
	return &Index{local: local, scheme: scheme, http: &http.Client{Transport: transport(c)}, failed: map[string]time.Time{},
		clients: map[string]searchindexv1connect.SearchNodeClient{}}
}

// see takes note of the replicas that can be searched.
func (x *Index) see(rows []db.SearchPlacementRow) {
	by := map[int][]db.SearchPlacementRow{}
	for _, r := range rows {
		if r.Ready && r.Live {
			by[int(r.Shard)] = append(by[int(r.Shard)], r)
		}
	}
	x.placement.Store(&by)
}

func (x *Index) client(addr string) searchindexv1connect.SearchNodeClient {
	x.mu.Lock()
	defer x.mu.Unlock()
	c, ok := x.clients[addr]
	if !ok {
		c = searchindexv1connect.NewSearchNodeClient(x.http, x.scheme+addr, connect.WithGRPC(), connect.WithReadMaxBytes(maxMessage))
		x.clients[addr] = c
	}
	return c
}

func (x *Index) fail(addr string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.failed[addr] = time.Now()
}

func (x *Index) shunned(addr string) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return time.Since(x.failed[addr]) < shun
}

// order is a shard's replicas in the order to ask them: this node's own,
// then those that answer, either first by the shard and the time so that
// they share the work.
func (x *Index) order(rows []db.SearchPlacementRow, turn int) []db.SearchPlacementRow {
	out := make([]db.SearchPlacementRow, 0, len(rows))
	for i := range rows {
		out = append(out, rows[(i+turn)%len(rows)])
	}
	rank := func(r db.SearchPlacementRow) int {
		switch {
		case r.Node == x.local.cfg.Name:
			return 0
		case x.shunned(r.Addr):
			return 2
		}
		return 1
	}
	slices.SortStableFunc(out, func(a, b db.SearchPlacementRow) int { return cmp.Compare(rank(a), rank(b)) })
	return out
}

// SearchIssues is a page of the issues in scope that match q. It's
// search.ErrIndexUnavailable when some shard can't be searched: part of an
// answer isn't given as the whole.
func (x *Index) SearchIssues(ctx context.Context, scope []search.RepoScope, q search.IndexedIssues, p search.Page) (search.Hits, error) {
	scopes := map[int]*pb.ShardScope{}
	for _, r := range scope {
		s := ShardOf(r.Repo, x.local.shards)
		sc := scopes[s]
		if sc == nil {
			sc = &pb.ShardScope{Shard: int32(s)} // #nosec G115 -- a shard is below the index's shard count, an int32 in the database
			scopes[s] = sc
		}
		sc.Repos = append(sc.Repos, r.Repo[:])
		if r.Pulls {
			sc.PullRepos = append(sc.PullRepos, r.Repo[:])
		}
		if r.Confidential {
			sc.ConfidentialRepos = append(sc.ConfidentialRepos, r.Repo[:])
		}
		if r.Authored {
			sc.AuthorRepos = append(sc.AuthorRepos, r.Repo[:])
		}
		if r.Assigned {
			sc.AssigneeRepos = append(sc.AssigneeRepos, r.Repo[:])
		}
	}
	if len(scopes) == 0 {
		return search.Hits{}, nil
	}
	where := x.placement.Load()
	if where == nil {
		return search.Hits{}, search.ErrIndexUnavailable
	}
	replicas := map[int][]db.SearchPlacementRow{}
	turn := int(time.Now().UnixNano()/1000) & 0xffff
	for s := range scopes {
		replicas[s] = x.order((*where)[s], turn+s)
	}
	iq := issueQuery(q)
	limit := min(p.Offset+p.Limit, search.MaxResults)
	var got []*pb.ShardHits
	for round := 0; len(scopes) > 0; round++ {
		byAddr := map[string]*pb.SearchIssuesRequest{}
		for s, sc := range scopes {
			if round >= len(replicas[s]) {
				return search.Hits{}, fmt.Errorf("%w: shard %d is on no node that answers", search.ErrIndexUnavailable, s)
			}
			r := replicas[s][round]
			req := byAddr[r.Addr]
			if req == nil {
				req = &pb.SearchIssuesRequest{Query: iq, Limit: int32(limit)} // #nosec G115 -- at most search.MaxResults
				byAddr[r.Addr] = req
			}
			sc.Epoch = r.Epoch
			req.Shards = append(req.Shards, sc)
		}
		var wg sync.WaitGroup
		var mu sync.Mutex
		for addr, req := range byAddr {
			wg.Go(func() {
				res := x.ask(ctx, addr, req)
				mu.Lock()
				defer mu.Unlock()
				got = append(got, res...)
			})
		}
		wg.Wait()
		if err := ctx.Err(); err != nil {
			return search.Hits{}, err
		}
		for _, h := range got {
			delete(scopes, int(h.Shard))
		}
	}
	return merge(got, iq, p), nil
}

// ask searches shards on one node, and gives those it answered for.
func (x *Index) ask(ctx context.Context, addr string, req *pb.SearchIssuesRequest) []*pb.ShardHits {
	cctx, cancel := context.WithTimeout(ctx, attempt)
	defer cancel()
	var res *pb.SearchIssuesResponse
	var err error
	if addr == x.local.cfg.Advertise {
		res, err = x.local.searchHere(cctx, req)
	} else {
		var r *connect.Response[pb.SearchIssuesResponse]
		if r, err = x.client(addr).SearchIssues(cctx, connect.NewRequest(req)); err == nil {
			res = r.Msg
		}
	}
	if err != nil {
		if ctx.Err() == nil { // the node's failure, not a caller gone
			x.fail(addr)
			x.local.cfg.Logger.Warn("search node", "addr", addr, "err", err)
		}
		return nil
	}
	asked := map[int32]bool{}
	for _, s := range req.Shards {
		asked[s.Shard] = true
	}
	return slices.DeleteFunc(res.Shards, func(h *pb.ShardHits) bool {
		ok := !h.Unavailable && asked[h.Shard]
		delete(asked, h.Shard)
		return !ok
	})
}

func issueQuery(q search.IndexedIssues) *pb.IssueQuery {
	id := func(p *uuid.UUID) []byte {
		if p == nil {
			return nil
		}
		return p[:]
	}
	out := &pb.IssueQuery{Text: q.Text, Kind: q.Kind, State: q.State, Merged: q.Merged, Draft: q.Draft,
		Author: id(q.Author), Assignee: id(q.Assignee), Labels: q.Labels, Sort: q.Sort, Descending: q.Desc,
		Confidential: q.Confidential, Viewer: id(q.Viewer)}
	return out
}

// merge is the page p of the shards' hits, in sortOrder's order.
func merge(shards []*pb.ShardHits, q *pb.IssueQuery, p search.Page) search.Hits {
	var out search.Hits
	var all []*pb.Hit
	for _, s := range shards {
		out.Total += int(s.Total)
		all = append(all, s.Hits...)
	}
	slices.SortFunc(all, func(a, b *pb.Hit) int { return compare(q, a, b) })
	for _, h := range all[min(p.Offset, len(all)):min(p.Offset+p.Limit, len(all))] {
		id, err := uuid.FromBytes(h.Id)
		if err != nil {
			continue
		}
		out.Items = append(out.Items, search.Hit{ID: id, Score: h.Score})
	}
	return out
}

func compare(q *pb.IssueQuery, a, b *pb.Hit) int {
	first := 0
	switch q.Sort {
	case "best-match":
		first = cmp.Compare(b.Score, a.Score)
	case "updated":
		first = cmp.Compare(a.UpdatedUs, b.UpdatedUs)
	case "comments":
		first = cmp.Compare(a.Comments, b.Comments)
	case "created":
		first = cmp.Compare(a.CreatedUs, b.CreatedUs)
	}
	if q.Sort != "best-match" && q.Descending {
		first = -first
	}
	return cmp.Or(first, cmp.Compare(b.CreatedUs, a.CreatedUs), cmp.Compare(b.Number, a.Number), slices.Compare(a.Id, b.Id))
}
