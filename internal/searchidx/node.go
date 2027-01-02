package searchidx

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	pb "github.com/hyperspike/hagane/internal/searchidx/gen/searchindex/v1"
	"github.com/hyperspike/hagane/internal/searchidx/gen/searchindex/v1/searchindexv1connect"
	"github.com/hyperspike/hagane/internal/store/db"
)

const (
	batchSize = 200
	// maxHits is the most hits a shard gives (search.MaxResults).
	maxHits = 1000
	// maxMessage bounds a request: 16 bytes a repo, twice.
	maxMessage = 32 << 20
	// keepLog is how long a change is kept for a replica that's behind;
	// one further behind is rebuilt.
	keepLog = 24 * time.Hour
)

// Config is a node's.
type Config struct {
	// Pool is Hagane's database as hagane_app, with no request (a worker).
	Pool *pgxpool.Pool
	// Dir keeps the node's shards. It may be lost: they're rebuilt.
	Dir string
	// Name is the node's, its own and the same after a restart.
	Name string
	// Listener takes the other nodes' searches; Advertise is the
	// host:port they reach it at (the listener's when empty).
	Listener  net.Listener
	Advertise string
	// TLS is required unless Listener is on loopback.
	TLS TLSFiles
	// Shards (16) and Replicas (2) shape an index that doesn't exist yet.
	Shards, Replicas int
	// TTL is how long a silent node keeps its shards (10 s), Tick how
	// often a node says it's alive and looks at the placement (1 s), and
	// Poll how often a replica reads the change log (500 ms).
	TTL, Tick, Poll time.Duration
	Logger          *slog.Logger
}

// Node holds some of the index's replicas, keeps them up to date, and
// searches: SearchIssues is Index's.
type Node struct {
	*Index
	cfg      Config
	instance uuid.UUID
	id       uuid.UUID // the index's
	shards   int
	q        *db.Queries
	srv      *http.Server
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	// beat is when the node last told Postgres it's alive, as nanoseconds
	// since start. Past the TTL others may hold its shards, so it stops
	// answering.
	start time.Time
	beat  atomic.Int64

	mu   sync.RWMutex
	held map[int]*replica // by shard
}

// replica is a shard the node holds.
type replica struct {
	n     *Node
	shard int
	slot  int
	epoch int64
	stop  context.CancelFunc
	done  chan struct{}
	// at is the transaction every change before which is indexed.
	at atomic.Int64

	mu    sync.RWMutex // held for reading while searching
	ix    *shard
	ready bool
}

// Start joins the index's nodes, creating the index if there is none.
func Start(ctx context.Context, cfg Config) (*Node, error) {
	if cfg.Shards < 0 || cfg.Shards > math.MaxInt32 || cfg.Replicas < 0 || cfg.Replicas > math.MaxInt32 {
		return nil, fmt.Errorf("searchidx: %d shards of %d replicas", cfg.Shards, cfg.Replicas)
	}
	if cfg.Shards == 0 {
		cfg.Shards = 16
	}
	if cfg.Replicas == 0 {
		cfg.Replicas = 2
	}
	if cfg.TTL == 0 {
		cfg.TTL = 10 * time.Second
	}
	if cfg.Tick == 0 {
		cfg.Tick = time.Second
	}
	if cfg.Poll == 0 {
		cfg.Poll = 500 * time.Millisecond
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Advertise == "" {
		cfg.Advertise = cfg.Listener.Addr().String()
	}
	var server, client *tls.Config
	if !cfg.TLS.empty() {
		var err error
		if server, client, err = cfg.TLS.configs(); err != nil {
			return nil, err
		}
	} else if !loopback(cfg.Listener.Addr()) {
		return nil, errCleartext
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, err
	}
	n := &Node{cfg: cfg, instance: uuid.New(), q: db.New(cfg.Pool), held: map[int]*replica{}, start: time.Now()}
	shape, err := n.q.SearchInit(ctx, db.SearchInitParams{Shards: int32(cfg.Shards), Replicas: int32(cfg.Replicas)}) // #nosec G115 -- Start checks both fit an int32 above
	if err != nil {
		return nil, fmt.Errorf("searchidx: %w", err)
	}
	n.id, n.shards = shape.ID, int(shape.Shards)
	n.Index = newIndex(n, client)
	if _, err := n.heartbeat(ctx, true); err != nil {
		return nil, fmt.Errorf("searchidx: %w", err)
	}

	mux := http.NewServeMux()
	mux.Handle(searchindexv1connect.NewSearchNodeHandler(handler{n}, connect.WithReadMaxBytes(maxMessage)))
	n.srv = &http.Server{Handler: mux, TLSConfig: server, ReadHeaderTimeout: 5 * time.Second, Protocols: new(http.Protocols),
		ErrorLog: slog.NewLogLogger(cfg.Logger.Handler(), slog.LevelWarn)}
	n.ctx, n.cancel = context.WithCancel(context.WithoutCancel(ctx))
	go func() {
		var err error
		if server != nil {
			n.srv.Protocols.SetHTTP2(true)
			err = n.srv.ServeTLS(cfg.Listener, "", "")
		} else {
			n.srv.Protocols.SetUnencryptedHTTP2(true)
			err = n.srv.Serve(cfg.Listener)
		}
		if !errors.Is(err, http.ErrServerClosed) {
			cfg.Logger.Error("search node stopped listening", "err", err)
		}
	}()
	n.wg.Add(1)
	go n.run()
	return n, nil
}

// Close leaves the others to answer. The node keeps its claims, so that a
// restart within the TTL takes its shards up again where they were.
func (n *Node) Close() error {
	n.cancel()
	n.wg.Wait()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, r := range n.replicas() {
		_, _ = n.q.SearchSetReady(ctx, db.SearchSetReadyParams{Shard: int32(r.shard), Slot: int32(r.slot), Epoch: r.epoch, // #nosec G115 -- a shard and slot are below the index's counts, int32s in the database
			Node: n.cfg.Name, Ready: false})
		n.drop(r, false)
	}
	return n.srv.Shutdown(ctx)
}

// Crash stops the node as a crash would, telling nobody: for tests.
func (n *Node) Crash() {
	_ = n.srv.Close()
	n.cancel()
	n.wg.Wait()
	for _, r := range n.replicas() {
		n.drop(r, false)
	}
}

// Sync waits until everything committed by now is searchable: every shard
// is, as each of nodes sees it, and every replica they hold has caught up.
// It's for tests, and for a tool that must know.
func Sync(ctx context.Context, nodes ...*Node) error {
	h, err := nodes[0].q.SearchHorizon(ctx)
	if err != nil {
		return err
	}
	for {
		ok := true
		for _, n := range nodes {
			where := n.placement.Load()
			ok = ok && where != nil && len(*where) == n.shards
			for _, r := range n.replicas() {
				r.mu.RLock()
				ok = ok && r.ready && r.at.Load() >= h.Next
				r.mu.RUnlock()
			}
		}
		if ok {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// Shards is how many replicas the node holds and can be searched.
func (n *Node) Shards() int {
	c := 0
	for _, r := range n.replicas() {
		r.mu.RLock()
		if r.ready {
			c++
		}
		r.mu.RUnlock()
	}
	return c
}

func (n *Node) replicas() []*replica {
	n.mu.RLock()
	defer n.mu.RUnlock()
	out := make([]*replica, 0, len(n.held))
	for _, r := range n.held {
		out = append(out, r)
	}
	return out
}

// heartbeat says the node is alive; false when another process has its
// name now.
func (n *Node) heartbeat(ctx context.Context, starting bool) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, n.cfg.TTL/2)
	defer cancel()
	at := time.Since(n.start) // before asking: Postgres's clock is later
	ok, err := n.q.SearchHeartbeat(ctx, db.SearchHeartbeatParams{Node: n.cfg.Name, Instance: n.instance, Addr: n.cfg.Advertise, Starting: starting})
	if ok && err == nil {
		n.beat.Store(int64(at))
	}
	return ok, err
}

// alive is whether the node may still answer for its shards.
func (n *Node) alive() bool {
	return n.ctx.Err() == nil && time.Since(n.start)-time.Duration(n.beat.Load()) < n.cfg.TTL
}

func (n *Node) run() {
	defer n.wg.Done()
	trim := time.Now().Add(time.Minute)
	for {
		ok, err := n.heartbeat(n.ctx, false)
		switch {
		case err != nil:
			if n.ctx.Err() == nil {
				n.cfg.Logger.Warn("search node heartbeat", "err", err)
			}
		case !ok:
			n.cfg.Logger.Error("another process runs as this search node: this one stops answering", "node", n.cfg.Name)
			for _, r := range n.replicas() {
				n.drop(r, false)
			}
			return
		default:
			if err := n.place(n.ctx); err != nil && n.ctx.Err() == nil {
				n.cfg.Logger.Warn("search placement", "err", err)
			}
		}
		if time.Now().After(trim) {
			trim = time.Now().Add(10 * time.Minute)
			if _, err := n.q.SearchTrim(n.ctx, time.Now().Add(-keepLog)); err != nil && n.ctx.Err() == nil {
				n.cfg.Logger.Warn("search log trim", "err", err)
			}
		}
		select {
		case <-n.ctx.Done():
			return
		case <-time.After(n.cfg.Tick):
		}
	}
}

// place looks at who holds what, and takes or gives up replicas so that
// the live nodes hold about as many each.
func (n *Node) place(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, n.cfg.TTL/2)
	defer cancel()
	live, err := n.q.SearchLiveNodes(ctx, n.cfg.TTL.Seconds())
	if err != nil {
		return err
	}
	rows, err := n.q.SearchPlacement(ctx, n.cfg.TTL.Seconds())
	if err != nil {
		return err
	}
	b := balance{me: n.cfg.Name, count: map[string]int{n.cfg.Name: 0}, on: map[int32][]string{}, slots: len(rows)}
	for _, id := range live {
		b.count[id] = 0
	}
	mine := map[int]db.SearchPlacementRow{}
	for _, r := range rows {
		if r.Live {
			b.count[r.Node]++
			b.on[r.Shard] = append(b.on[r.Shard], r.Node)
		}
		if r.Node == n.cfg.Name {
			mine[int(r.Shard)] = r
		}
	}
	// A claim the node lost is dropped.
	for _, r := range n.replicas() {
		if m, ok := mine[r.shard]; !ok || int(m.Slot) != r.slot || m.Epoch != r.epoch {
			n.drop(r, !ok)
		}
	}
	// One an earlier process of this node made isn't its to search yet.
	n.see(slices.DeleteFunc(slices.Clone(rows), func(r db.SearchPlacementRow) bool {
		return r.Node == n.cfg.Name && !n.holds(int(r.Shard))
	}))

	// Random, so that nodes starting together don't race for the same
	// ones; but first a shard no live node holds.
	rand.Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] })
	slices.SortStableFunc(rows, func(x, y db.SearchPlacementRow) int {
		return min(len(b.on[x.Shard]), 1) - min(len(b.on[y.Shard]), 1)
	})
	for _, r := range rows {
		own := r.Node == n.cfg.Name
		switch {
		case own && n.holds(int(r.Shard)):
			continue
		case own: // from before a restart
		case r.Live || !b.takes(r.Shard):
			continue
		}
		epoch, err := n.q.SearchClaim(ctx, db.SearchClaimParams{Shard: r.Shard, Slot: r.Slot, Epoch: r.Epoch, Node: n.cfg.Name,
			Instance: n.instance, TtlSeconds: n.cfg.TTL.Seconds()})
		if err != nil {
			return err
		}
		if epoch == 0 {
			continue
		}
		if !own {
			b.count[b.me]++
			b.on[r.Shard] = append(b.on[r.Shard], b.me)
		}
		n.hold(int(r.Shard), int(r.Slot), epoch)
	}
	// One at a time, and only a shard another node can answer for.
	for _, r := range n.replicas() {
		if !b.gives(int32(r.shard)) { // #nosec G115 -- a shard is below the index's shard count, an int32 in the database
			continue
		}
		ok, err := n.q.SearchRelease(ctx, db.SearchReleaseParams{Shard: int32(r.shard), Slot: int32(r.slot), Epoch: r.epoch, // #nosec G115 -- a shard and slot are below the index's counts, int32s in the database
			Node: n.cfg.Name, TtlSeconds: n.cfg.TTL.Seconds()})
		if err != nil {
			return err
		}
		if ok {
			n.drop(r, true)
			break
		}
	}
	return nil
}

// balance decides which replicas a node takes and gives up, from what the
// live nodes hold.
type balance struct {
	me    string
	count map[string]int     // replicas held, by live node
	on    map[int32][]string // the live nodes holding each shard
	slots int
}

// takes is whether the node should claim a free replica of a shard: when
// nobody has the shard, when the node has less than its share, or when no
// node that could take it has fewer. So some node always takes it, unless
// every one already has the shard.
func (b balance) takes(shard int32) bool {
	on := b.on[shard]
	if slices.Contains(on, b.me) {
		return false
	}
	if len(on) == 0 || b.count[b.me] < b.slots/len(b.count) {
		return true
	}
	for id, c := range b.count {
		if c < b.count[b.me] && !slices.Contains(on, id) {
			return false
		}
	}
	return true
}

// gives is whether the node should give up a shard: when it has more than
// its share, and some node without the shard has at least two fewer.
func (b balance) gives(shard int32) bool {
	if b.count[b.me] <= b.slots/len(b.count) {
		return false
	}
	for id, c := range b.count {
		if c <= b.count[b.me]-2 && !slices.Contains(b.on[shard], id) {
			return true
		}
	}
	return false
}

func (n *Node) holds(shard int) bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.held[shard] != nil
}

func (n *Node) dir(shard int) string {
	return filepath.Join(n.cfg.Dir, fmt.Sprintf("shard-%04d", shard))
}

// hold starts keeping a replica the node has claimed.
func (n *Node) hold(shard, slot int, epoch int64) {
	ctx, cancel := context.WithCancel(n.ctx)
	r := &replica{n: n, shard: shard, slot: slot, epoch: epoch, stop: cancel, done: make(chan struct{})}
	n.mu.Lock()
	n.held[shard] = r
	n.mu.Unlock()
	go r.run(ctx)
}

// drop stops keeping a replica, and deletes its files if another node is
// to hold it.
func (n *Node) drop(r *replica, remove bool) {
	r.stop()
	<-r.done
	n.mu.Lock()
	if n.held[r.shard] == r {
		delete(n.held, r.shard)
	}
	n.mu.Unlock()
	r.close()
	if remove {
		if err := os.RemoveAll(n.dir(r.shard)); err != nil {
			n.cfg.Logger.Warn("search shard files", "shard", r.shard, "err", err)
		}
	}
}

func (r *replica) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ix != nil {
		_ = r.ix.ix.Close()
		r.ix, r.ready = nil, false
	}
}

func (r *replica) want() meta {
	return meta{Index: r.n.id, Version: version, Shards: r.n.shards, Shard: r.shard}
}

func (r *replica) run(ctx context.Context) {
	defer close(r.done)
	if ix := openShard(r.n.dir(r.shard), r.want()); ix != nil {
		r.mu.Lock()
		r.ix = ix
		r.mu.Unlock()
	}
	for {
		err := r.catchUp(ctx)
		if err == nil {
			r.at.Store(r.ix.meta.XID)
		}
		if err == nil && !r.ready {
			var ok bool
			ok, err = r.n.q.SearchSetReady(ctx, db.SearchSetReadyParams{Shard: int32(r.shard), Slot: int32(r.slot), Epoch: r.epoch, // #nosec G115 -- a shard and slot are below the index's counts, int32s in the database
				Node: r.n.cfg.Name, Ready: true})
			if err == nil && ok {
				r.mu.Lock()
				r.ready = true
				r.mu.Unlock()
			}
		}
		wait := r.n.cfg.Poll
		if err != nil && ctx.Err() == nil {
			r.n.cfg.Logger.Warn("search shard", "shard", r.shard, "err", err)
			wait = max(wait, time.Second)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// catchUp brings the replica to what Postgres holds now, from the change
// log, or from nothing when it has no files the log reaches back to.
func (r *replica) catchUp(ctx context.Context) error {
	h, err := r.n.q.SearchHorizon(ctx)
	if err != nil {
		return err
	}
	// A log trimmed past it, or a database restored to before it.
	if r.ix == nil || r.ix.meta.XID <= h.Trimmed || r.ix.meta.XID > h.Next {
		if err := r.rebuild(ctx); err != nil {
			return err
		}
		if h, err = r.n.q.SearchHorizon(ctx); err != nil {
			return err
		}
	}
	for {
		at := r.ix.meta
		rows, err := r.n.q.SearchChanges(ctx, db.SearchChangesParams{Shard: int32(r.shard), AfterXid: at.XID, AfterSeq: at.Seq, // #nosec G115 -- a shard is below the index's shard count, an int32 in the database
			UntilXid: h.Oldest, Lim: batchSize})
		if err != nil {
			return err
		}
		next := at
		if len(rows) < batchSize {
			next.XID, next.Seq = max(h.Oldest, at.XID), 0
			if next.XID == at.XID {
				next.Seq = at.Seq
			}
		} else {
			next.XID, next.Seq = rows[len(rows)-1].Xid, rows[len(rows)-1].Seq
		}
		if len(rows) == 0 {
			// Written down now and then, so that a restart doesn't find
			// itself behind the log.
			if next.XID-at.XID < 10000 {
				r.ix.meta = next
				return nil
			}
			return r.ix.write(nil, nil, &next)
		}
		ids := make([]uuid.UUID, 0, len(rows))
		for _, c := range rows {
			ids = append(ids, c.IssueID)
		}
		slices.SortFunc(ids, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
		ids = slices.Compact(ids)
		docs, err := r.n.q.SearchDocs(ctx, db.SearchDocsParams{Shard: int32(r.shard), Ids: ids}) // #nosec G115 -- a shard is below the index's shard count, an int32 in the database
		if err != nil {
			return err
		}
		if err := r.ix.write(ids, docs, &next); err != nil {
			return err
		}
		if len(rows) < batchSize {
			return nil
		}
	}
}

// rebuild indexes every issue of the shard afresh.
func (r *replica) rebuild(ctx context.Context) error {
	r.mu.Lock()
	r.ready = false
	r.mu.Unlock()
	if _, err := r.n.q.SearchSetReady(ctx, db.SearchSetReadyParams{Shard: int32(r.shard), Slot: int32(r.slot), Epoch: r.epoch, // #nosec G115 -- a shard and slot are below the index's counts, int32s in the database
		Node: r.n.cfg.Name, Ready: false}); err != nil {
		return err
	}
	r.close()
	ix, err := createShard(r.n.dir(r.shard))
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.ix = ix
	r.mu.Unlock()
	began := time.Now()
	n, err := r.scan(ctx, ix)
	if err != nil {
		r.close() // unfinished: start again
		return err
	}
	r.n.cfg.Logger.Info("search shard built", "shard", r.shard, "issues", n, "took", time.Since(began).Round(time.Millisecond))
	return nil
}

func (r *replica) scan(ctx context.Context, ix *shard) (int, error) {
	h, err := r.n.q.SearchHorizon(ctx)
	if err != nil {
		return 0, err
	}
	// Wait out the transactions under way. One that began before the
	// index was made may not have logged its changes, and the scan must
	// see them; every later one logs.
	for began := h.Next; h.Oldest < began; {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
		if h, err = r.n.q.SearchHorizon(ctx); err != nil {
			return 0, err
		}
	}
	at := r.want()
	at.XID = h.Oldest
	total, after := 0, uuid.Nil
	for {
		ids, err := r.n.q.SearchScan(ctx, db.SearchScanParams{Shard: int32(r.shard), AfterID: after, Lim: batchSize}) // #nosec G115 -- a shard is below the index's shard count, an int32 in the database
		if err != nil {
			return 0, err
		}
		if len(ids) == 0 {
			// Only now do the files say what they are.
			return total, ix.write(nil, nil, &at)
		}
		docs, err := r.n.q.SearchDocs(ctx, db.SearchDocsParams{Shard: int32(r.shard), Ids: ids}) // #nosec G115 -- a shard is below the index's shard count, an int32 in the database
		if err != nil {
			return 0, err
		}
		if err := ix.write(nil, docs, nil); err != nil {
			return 0, err
		}
		total, after = total+len(docs), ids[len(ids)-1]
	}
}

// handler answers the other nodes.
type handler struct{ n *Node }

func (h handler) SearchIssues(ctx context.Context, req *connect.Request[pb.SearchIssuesRequest]) (*connect.Response[pb.SearchIssuesResponse], error) {
	res, err := h.n.searchHere(ctx, req.Msg)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return connect.NewResponse(res), nil
}

// searchHere searches shards this node holds.
func (n *Node) searchHere(ctx context.Context, req *pb.SearchIssuesRequest) (*pb.SearchIssuesResponse, error) {
	if req.Query == nil {
		return nil, errors.New("no query")
	}
	out := &pb.SearchIssuesResponse{Shards: make([]*pb.ShardHits, len(req.Shards))}
	errs := make([]error, len(req.Shards))
	var wg sync.WaitGroup
	for i, sc := range req.Shards {
		wg.Go(func() { out.Shards[i], errs[i] = n.searchShard(ctx, req, sc) })
	}
	wg.Wait()
	return out, errors.Join(errs...)
}

func (n *Node) searchShard(ctx context.Context, req *pb.SearchIssuesRequest, sc *pb.ShardScope) (*pb.ShardHits, error) {
	no := &pb.ShardHits{Shard: sc.Shard, Unavailable: true}
	n.mu.RLock()
	r := n.held[int(sc.Shard)]
	n.mu.RUnlock()
	if r == nil || r.epoch != sc.Epoch || !n.alive() {
		return no, nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if !r.ready || r.ix == nil {
		return no, nil
	}
	hits, total, err := r.ix.search(ctx, req.Query, sc, min(max(int(req.Limit), 0), maxHits))
	if err != nil {
		return nil, fmt.Errorf("shard %d: %w", sc.Shard, err)
	}
	return &pb.ShardHits{Shard: sc.Shard, Total: total, Hits: hits}, nil
}
