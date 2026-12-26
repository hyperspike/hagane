package server_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/search"
	"github.com/hyperspike/hagane/internal/searchidx"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

// countedIndex counts the searches an index answered, and those it left
// to Postgres.
type countedIndex struct {
	search.IssueIndex
	answered, left atomic.Int64
}

func (c *countedIndex) SearchIssues(ctx context.Context, scope []search.RepoScope, q search.IndexedIssues, p search.Page) (search.Hits, error) {
	h, err := c.IssueIndex.SearchIssues(ctx, scope, q, p)
	if err != nil {
		c.left.Add(1)
	} else {
		c.answered.Add(1)
	}
	return h, err
}

type indexHarness struct {
	*harness
	nodes []*searchidx.Node // the server searches through the first
	ix    *countedIndex
	dir   string
}

const indexShards = 8

func (h *indexHarness) start(t *testing.T, d *pgtest.DB, name string) *searchidx.Node {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	n, err := searchidx.Start(ctx, searchidx.Config{Pool: d.App, Dir: filepath.Join(h.dir, name), Name: name, Listener: l,
		Shards: indexShards, Replicas: 2, TTL: 2 * time.Second, Tick: 50 * time.Millisecond, Poll: 20 * time.Millisecond})
	if err != nil {
		t.Fatalf("start %s: %v", name, err)
	}
	return n
}

func (h *indexHarness) sync() {
	h.t.Helper()
	c, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	if err := searchidx.Sync(c, h.nodes...); err != nil {
		h.t.Fatalf("the index didn't catch up: %v", err)
	}
}

// replicated waits until the nodes hold every replica between them.
func (h *indexHarness) replicated(want int) {
	h.t.Helper()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var held []int
		sum := 0
		for _, n := range h.nodes {
			held = append(held, n.Shards())
			sum += n.Shards()
		}
		if sum == want {
			return
		}
		if time.Now().After(end) {
			h.t.Fatalf("the nodes hold %v, want %d in all", held, want)
		}
	}
}

func newIndexHarness(t *testing.T, nodes int) *indexHarness {
	t.Helper()
	h := &indexHarness{dir: t.TempDir()}
	s := servertest.NewWithIssueIndex(t, func(d *pgtest.DB) search.IssueIndex {
		for i := range nodes {
			h.nodes = append(h.nodes, h.start(t, d, fmt.Sprintf("n%d", i)))
		}
		h.ix = &countedIndex{IssueIndex: h.nodes[0]}
		return h.ix
	})
	t.Cleanup(func() {
		for _, n := range h.nodes {
			_ = n.Close()
		}
	})
	ts := httptest.NewServer(newConformance(t).wrap(server.New(s.Server)))
	t.Cleanup(ts.Close)
	h.harness = &harness{t: t, srv: s, ts: ts}
	return h
}

func (h *indexHarness) refs(c *client.ClientWithResponses, q string) []string {
	h.t.Helper()
	r, err := c.SearchIssuesWithResponse(ctx, &client.SearchIssuesParams{Q: q})
	want(h.t, "search "+q, r, err, 200)
	got := []string{}
	for _, it := range r.JSON200.Items {
		got = append(got, fmt.Sprintf("%s#%d", it.Repository.Name, it.Number))
	}
	if r.JSON200.TotalCount != len(got) {
		h.t.Errorf("%q: total %d of %v", q, r.JSON200.TotalCount, got)
	}
	return got
}

// TestSearchIndex is TestSearch with the distributed index answering, on
// three nodes, one of which crashes once the issues are written: the
// others answer at once from the shards' other replicas, and then make
// new ones of those it held.
func TestSearchIndex(t *testing.T) {
	t.Parallel()
	h := newIndexHarness(t, 3)
	h.sync()
	h.replicated(2 * indexShards)
	testSearch(t, h.harness, func() {
		h.sync()
		if h.nodes[2].Shards() == 0 {
			t.Fatal("the node to crash holds nothing")
		}
		h.nodes[2].Crash()
		h.nodes = h.nodes[:2]
	})
	if h.ix.left.Load() != 0 || h.ix.answered.Load() == 0 {
		t.Fatalf("the index answered %d searches and left Postgres %d, want none left", h.ix.answered.Load(), h.ix.left.Load())
	}
	h.replicated(2 * indexShards)
	bob := h.as(fixture.TokenBob)
	if got := h.refs(bob, "crash"); !slices.Equal(got, []string{"widgets#1", "site#1"}) {
		t.Fatalf("after the shards moved: %v", got)
	}
}

// TestSearchIndexFollows: every write that changes what a search finds
// reaches the index, whichever table it's to.
func TestSearchIndexFollows(t *testing.T) {
	t.Parallel()
	h := newIndexHarness(t, 1) // one node: it holds one replica of each shard
	bob := h.as(fixture.TokenBob)
	check := func(q string, wantRefs ...string) {
		t.Helper()
		h.sync()
		if got := h.refs(bob, q); !slices.Equal(got, append([]string{}, wantRefs...)) {
			t.Fatalf("%q: got %v, want %v", q, got, wantRefs)
		}
	}
	i, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Leaky valve", Body: ptr("drips at night")})
	want(t, "issue", i, err, 201)
	check("valve", "widgets#1")
	check(`"drips at" -morning`, "widgets#1")
	check(`"at drips"`)
	check("VALVE or nothing", "widgets#1")
	check("valve -night")
	u, err := bob.UpdateIssueWithResponse(ctx, "acme", "widgets", 1, client.UpdateIssue{Title: ptr("Leaky tap")})
	want(t, "retitle", u, err, 200)
	check("valve")
	check("tap", "widgets#1")

	c, err := bob.CreateIssueCommentWithResponse(ctx, "acme", "widgets", 1, client.IssueCommentBody{Body: "It's the washer."})
	want(t, "comment", c, err, 201)
	check("washer", "widgets#1")
	d, err := bob.DeleteIssueCommentWithResponse(ctx, "acme", "widgets", 1, c.JSON201.Id)
	want(t, "delete the comment", d, err, 204)
	check("washer")

	l, err := bob.CreateLabelWithResponse(ctx, "acme", "widgets", client.CreateLabel{Name: "Plumbing", Color: "#d73a4a"})
	want(t, "label", l, err, 201)
	al, err := bob.AddIssueLabelsWithResponse(ctx, "acme", "widgets", 1, client.IssueLabelNames{Labels: []string{"plumbing"}})
	want(t, "labelled", al, err, 200)
	check("label:PLUMBING", "widgets#1")
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE labels SET name = 'pipes' WHERE name = 'Plumbing'`); err != nil {
		t.Fatal(err)
	}
	check("label:plumbing")
	check("label:pipes tap", "widgets#1")

	closed := client.Closed
	u, err = bob.UpdateIssueWithResponse(ctx, "acme", "widgets", 1, client.UpdateIssue{State: &closed})
	want(t, "close", u, err, 200)
	check("tap is:open")
	check("tap is:closed", "widgets#1")

	// A log trimmed past a stopped node: it starts afresh, and is right.
	h.nodes[0].Crash()
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE issues SET title = 'Leaky faucet' WHERE title = 'Leaky tap'`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `SELECT hagane_search_trim(clock_timestamp() + interval '1 minute')`); err != nil {
		t.Fatal(err)
	}
	h.nodes[0] = h.start(t, h.srv.DB, "n0")
	h.ix.IssueIndex = h.nodes[0]
	check("tap")
	check("faucet", "widgets#1")
	// And one restarted within the log goes on from its files.
	h.nodes[0].Crash()
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE issues SET title = 'Leaky pipe' WHERE title = 'Leaky faucet'`); err != nil {
		t.Fatal(err)
	}
	h.nodes[0] = h.start(t, h.srv.DB, "n0")
	h.ix.IssueIndex = h.nodes[0]
	check("faucet")
	check("pipe", "widgets#1")
	if n := h.ix.left.Load(); n != 0 {
		t.Errorf("%d searches were left to Postgres", n)
	}

	// With no node answering, Postgres does.
	h.nodes[0].Crash()
	if got := h.refs(bob, "pipe"); !slices.Equal(got, []string{"widgets#1"}) || h.ix.left.Load() != 1 {
		t.Errorf("with the index down: %v, %d left to Postgres", got, h.ix.left.Load())
	}
}

// TestSearchIndexPlacement: Go and Postgres agree on a repo's shard, a
// replica is claimed once per epoch, a node's name is one process's, and
// a request can't act as a worker.
func TestSearchIndexPlacement(t *testing.T) {
	t.Parallel()
	h := newIndexHarness(t, 1)
	h.sync()
	d := h.srv.DB
	for range 50 {
		id := uuid.New()
		var got int
		if err := d.Super.QueryRow(ctx, `SELECT hagane_search_shard($1, 16)`, id).Scan(&got); err != nil || got != searchidx.ShardOf(id, 16) {
			t.Fatalf("shard of %s: %d in Postgres (%v), %d in Go", id, got, err, searchidx.ShardOf(id, 16))
		}
	}
	other := uuid.New()
	var ok bool
	if err := d.App.QueryRow(ctx, `SELECT hagane_search_heartbeat('other', $1, 'nowhere:1', true)`, other).Scan(&ok); err != nil || !ok {
		t.Fatal(ok, err)
	}
	claim := func(slot int, epoch int64) (won int64) {
		t.Helper()
		if err := d.App.QueryRow(ctx, `SELECT hagane_search_claim(0, $1, $2, 'other', $3, '1 minute')`, slot, epoch, other).Scan(&won); err != nil {
			t.Fatal(err)
		}
		return won
	}
	var free, taken int
	var takenEpoch int64
	if err := d.Super.QueryRow(ctx, `SELECT slot FROM search_replicas WHERE shard = 0 AND node IS NULL`).Scan(&free); err != nil {
		t.Fatal(err)
	}
	if err := d.Super.QueryRow(ctx, `SELECT slot, epoch FROM search_replicas WHERE shard = 0 AND node = 'n0'`).Scan(&taken, &takenEpoch); err != nil {
		t.Fatal(err)
	}
	if won := claim(taken, takenEpoch); won != 0 {
		t.Error("claimed a live node's replica")
	}
	if won := claim(free, 0); won != 1 {
		t.Errorf("a free replica: epoch %d, want 1", won)
	}
	if won := claim(free, 0); won != 0 {
		t.Error("claimed again at an old epoch")
	}

	// Another process with n0's name: the first stops answering.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	usurper, err := searchidx.Start(ctx, searchidx.Config{Pool: d.App, Dir: t.TempDir(), Name: "n0", Listener: l})
	if err != nil {
		t.Fatal(err)
	}
	defer usurper.Crash()
	for end := time.Now().Add(10 * time.Second); h.nodes[0].Shards() != 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the first n0 still holds shards")
		}
	}
	if _, err := h.nodes[0].SearchIssues(ctx, []search.RepoScope{{Repo: uuid.MustParse(fixture.RepoWidgets)}},
		search.IndexedIssues{Issues: search.Issues{Sort: "created"}}, search.Page{Limit: 1}); err != nil && !errors.Is(err, search.ErrIndexUnavailable) {
		t.Errorf("a node without its name: %v", err)
	}
}
