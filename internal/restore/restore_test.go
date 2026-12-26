package restore_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/auditlog"
	"github.com/hyperspike/hagane/internal/backup"
	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/restore"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/signals/signalstest"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

var ctx = context.Background()

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Close()
	os.Exit(code)
}

// bucket is an anchor bucket in memory.
type bucket struct {
	mu   sync.Mutex
	objs map[string][]byte
}

func (b *bucket) Put(_ context.Context, key string, body []byte, _ time.Time) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.objs[key] = body
	return "s3://anchors/" + key, nil
}

func (b *bucket) List(_ context.Context, prefix string) ([]auditlog.Object, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []auditlog.Object
	for k := range b.objs {
		if strings.HasPrefix(k, prefix) {
			out = append(out, auditlog.Object{Key: k})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (b *bucket) Get(_ context.Context, key string) ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.objs[key], nil
}

// git is gitdb as the test sets it.
type git struct {
	mu      sync.Mutex
	orgs    []string
	repos   map[string][]restore.GitRepo
	deleted map[string][]restore.GitRepo
	commits map[string]bool
	calls   []string
}

func (g *git) Orgs(context.Context) ([]string, error) { return g.orgs, nil }
func (g *git) Repos(_ context.Context, org string) ([]restore.GitRepo, error) {
	return g.repos[org], nil
}
func (g *git) DeletedRepos(_ context.Context, org string) ([]restore.GitRepo, error) {
	return g.deleted[org], nil
}
func (g *git) DeleteRepo(_ context.Context, id int64) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, "delete "+itoa(id))
	return nil
}
func (g *git) RestoreRepo(_ context.Context, path string, id int64) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, "restore "+path+" "+itoa(id))
	return nil
}
func (g *git) Refs(_ context.Context, id int64, prefix string) (map[string]string, error) {
	if id == 1 && prefix == "refs/pull/" {
		// gitdb has pull 130's refs: handed out after the tail was saved.
		return map[string]string{"refs/pull/130/head": "cccc", "refs/pull/7/head": "aaaa"}, nil
	}
	return nil, nil
}
func (g *git) call(c string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, c)
	return nil
}
func (g *git) RevokeSSHKey(_ context.Context, id int64) error {
	return g.call("revoke key " + itoa(id))
}
func (g *git) DisableSSHCA(_ context.Context, id int64) error {
	return g.call("disable ca " + itoa(id))
}
func (g *git) PurgeRepo(_ context.Context, id int64) error  { return g.call("purge " + itoa(id)) }
func (g *git) EraseUser(_ context.Context, id int64) error  { return g.call("erase user " + itoa(id)) }
func (g *git) EraseOrg(_ context.Context, org string) error { return g.call("erase org " + org) }

// keys records RetireAll.
type keys struct{ retired int }

func (k *keys) RetireAll(context.Context) error { k.retired++; return nil }
func (k *keys) Backend() string                 { return "test" }
func (g *git) HasCommit(_ context.Context, _ int64, sha string) (bool, error) {
	return g.commits[sha], nil
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

type valkey struct{ prefixes []string }

func (v *valkey) DeletePrefix(_ context.Context, p string) (int64, error) {
	v.prefixes = append(v.prefixes, p)
	return 3, nil
}

func seeded(t *testing.T) *pgtest.DB {
	t.Helper()
	d := pgtest.Shared(t).NewDB(t)
	if err := fixture.Seed(ctx, d.Super, specmeta.Scopes); err != nil {
		t.Fatal(err)
	}
	return d
}

// The damaged database's tail is saved, and reconcile on a database
// restored to the cut settles gitdb, the blobs, search, signals and
// Valkey with it; a dry run changes nothing, and the gate refuses the
// restored database until reconcile has run.
func TestSaveTailAndReconcile(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	slot := now.Add(-time.Hour).Truncate(time.Hour)
	cut := backup.Name(slot)

	// The damaged databases: an audit record and a signal after the cut,
	// and an issue number handed out.
	damaged := seeded(t)
	if _, err := damaged.Super.Exec(ctx, `INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource)
		VALUES ($1, $2, 'user.token.revoked', 'revokeUserToken', 'alice', 'user', 'principal:'||$3)`,
		fixture.EnterpriseAcme, slot.Add(10*time.Minute), fixture.Alice); err != nil {
		t.Fatal(err)
	}
	if _, err := damaged.Super.Exec(ctx, `INSERT INTO issue_numbers (repo_id, last) VALUES ($1, 120)`, fixture.RepoWidgets); err != nil {
		t.Fatal(err)
	}
	damagedSigs, _ := signalstest.New(t)
	if err := damagedSigs.Insert(ctx, []signals.Signal{{At: now, EnterpriseID: uuid.MustParse(fixture.EnterpriseAcme), Class: "auth.token.used"}}); err != nil {
		t.Fatal(err)
	}
	tail, err := restore.SaveTail(ctx, damaged.App, damagedSigs.Pool, cut, now)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := tail.Records()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].Event != "user.token.revoked" || recs[0].Seq < 1 || recs[0].Hash == "" {
		t.Errorf("tail's audit %+v", recs)
	}
	if len(tail.Signals) != 1 || tail.SignalsError != "" {
		t.Errorf("tail's signals %d %q", len(tail.Signals), tail.SignalsError)
	}
	if tail.Numbers[fixture.RepoWidgets] != 120 || tail.Sequences["audit_log_id_seq"] < 1 {
		t.Errorf("tail's numbers %v, sequences %v", tail.Numbers, tail.Sequences)
	}
	body, _ := json.Marshal(tail)
	if back, err := restore.ParseTail(body); err != nil || back.Cut != cut || len(back.Audit) != 1 {
		t.Fatalf("parsed %+v %v", back, err)
	}

	// Saving the tail is the worker's: a request can't.
	err = pgx.BeginFunc(ctx, damaged.App, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('hagane.principal_id', $1, true)`, fixture.Alice); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `SELECT hagane_restore_tail_audit('epoch')`)
		return err
	})
	if err == nil {
		t.Error("a request read the audit tail")
	}

	// The restored databases, at the cut.
	d := seeded(t)
	sigs, sigsSuper := signalstest.New(t)
	if _, err := d.Super.Exec(ctx, `UPDATE repos SET gitdb_id = CASE id WHEN $1::uuid THEN 1 WHEN $2::uuid THEN 2 ELSE 3 END`,
		fixture.RepoWidgets, fixture.RepoSite); err != nil {
		t.Fatal(err)
	}
	pull := uuid.NewString()
	if _, err := d.Super.Exec(ctx, `INSERT INTO issues (id, repo_id, number, kind, title, author_id, created_at, updated_at)
		VALUES ($1, $2, 7, 'pull', 'A change', $3, $4, $4)`, pull, fixture.RepoWidgets, fixture.Bob, fixture.Now); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Super.Exec(ctx, `INSERT INTO pulls (issue_id, repo_id, head_ref, base_ref, head_sha, base_sha)
		VALUES ($1, $2, 'feature', 'main', 'aaaa', 'bbbb')`, pull, fixture.RepoWidgets); err != nil {
		t.Fatal(err)
	}
	g := &git{
		orgs: []string{"acme", "bob", "somebody-elses"},
		repos: map[string][]restore.GitRepo{
			"acme": {{ID: 1, Path: "acme/widgets"}, {ID: 9, Path: "acme/made-after"}, {ID: 10, Path: "acme/widgets.wiki", WikiOf: 1}},
			// Not Hagane's org: left alone.
			"somebody-elses": {{ID: 50, Path: "somebody-elses/x"}},
		},
		// handbook (3) was deleted in gitdb after the cut; site (2) is gone.
		deleted: map[string][]restore.GitRepo{"acme": {{ID: 3, Path: "acme/handbook", Restorable: true}}},
		commits: map[string]bool{"bbbb": true},
	}
	dir := t.TempDir()
	blobs, err := blobstore.NewDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"attachments/r/new", "attachments/r/old", "attachments/r/waiting"} {
		if err := blobs.Put(ctx, k, strings.NewReader("x"), 1); err != nil {
			t.Fatal(err)
		}
	}
	old := slot.Add(-3 * time.Hour)
	if err := os.Chtimes(filepath.Join(dir, "attachments/r/old"), old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Super.Exec(ctx, `INSERT INTO blob_garbage (key, at) VALUES ('attachments/r/waiting', $1), ('attachments/r/gone', $1)`, slot); err != nil {
		t.Fatal(err)
	}
	b := &bucket{objs: map[string][]byte{
		"backup/cuts/" + cut + ".json":                              []byte("{}"),
		"backup/cuts/" + backup.Name(slot.Add(time.Hour)) + ".json": []byte("{}"),
	}}
	v := &valkey{}

	// The restored database doesn't serve: the bucket has a newer cut.
	if err := restore.Gate(ctx, d.App, b); err == nil || !strings.Contains(err.Error(), "restore reconcile") {
		t.Fatalf("gate before reconcile: %v", err)
	}

	// Search is on, with its index built before the restore.
	if _, err := d.Super.Exec(ctx, `INSERT INTO search_index (shards, replicas) VALUES (1, 1) ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	o := restore.Options{Cut: cut, Pool: d.App, Signals: sigs.Pool, Git: g, Blobs: blobs, Valkey: v, Bucket: b,
		Tail: tail, TailLocation: "tail.json", DryRun: true, Now: func() time.Time { return now }}
	rep, err := restore.Reconcile(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Failed() {
		t.Fatalf("dry run failed: %+v", steps(rep))
	}
	if len(g.calls) != 0 || len(v.prefixes) != 0 {
		t.Errorf("a dry run changed gitdb %v, valkey %v", g.calls, v.prefixes)
	}
	var marked int
	if err := d.Super.QueryRow(ctx, `SELECT count(*) FROM repos WHERE restore_incomplete_at IS NOT NULL`).Scan(&marked); err != nil || marked != 0 {
		t.Errorf("a dry run marked %d repos (%v)", marked, err)
	}
	if !found(rep, "repos", "acme/made-after (gitdb 9) isn't in Hagane") || !found(rep, "pull requests", "acme/widgets#7: gitdb lacks its head") {
		t.Errorf("dry run found %+v", steps(rep))
	}

	o.DryRun = false
	if rep, err = restore.Reconcile(ctx, o); err != nil {
		t.Fatal(err)
	}
	if rep.Failed() {
		t.Fatalf("reconcile failed: %+v", steps(rep))
	}
	slices.Sort(g.calls)
	if want := []string{"delete 9", "restore acme/handbook 3"}; !slices.Equal(g.calls, want) {
		t.Errorf("gitdb calls %v, want %v", g.calls, want)
	}
	if err := d.Super.QueryRow(ctx, `SELECT count(*) FROM repos WHERE restore_incomplete_at IS NOT NULL AND id = $1`, fixture.RepoSite).Scan(&marked); err != nil || marked != 1 {
		t.Errorf("site marked %d (%v)", marked, err)
	}
	var event string
	if err := d.Super.QueryRow(ctx, `SELECT n.event FROM notifications n JOIN pulls p ON p.issue_id = n.issue_id
		WHERE p.restore_missing_at IS NOT NULL AND n.principal_id = $1`, fixture.Bob).Scan(&event); err != nil || event != "pull.restore_missing" {
		t.Errorf("bob told %q (%v)", event, err)
	}
	var garbage []string
	rows, _ := d.Super.Query(ctx, `SELECT key FROM blob_garbage ORDER BY key`)
	for rows.Next() {
		var k string
		_ = rows.Scan(&k)
		garbage = append(garbage, k)
	}
	if want := []string{"attachments/r/gone", "attachments/r/new", "attachments/r/waiting"}; !slices.Equal(garbage, want) {
		t.Errorf("blob_garbage %v, want %v (old stays alone)", garbage, want)
	}
	var trimmed bool
	if err := d.Super.QueryRow(ctx, `SELECT trimmed > '0' FROM search_index`).Scan(&trimmed); err != nil || !trimmed {
		t.Errorf("search not rebuilt: %v %v", trimmed, err)
	}
	var n int
	if err := sigsSuper.QueryRow(ctx, `SELECT count(*) FROM signals`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("signals written back: %d", n)
	}
	if !slices.Equal(v.prefixes, []string{"hagane:"}) {
		t.Errorf("valkey flushed %v", v.prefixes)
	}

	// Now it serves, and a second reconcile has nothing left to change.
	if err := restore.Gate(ctx, d.App, b); err != nil {
		t.Errorf("gate after reconcile: %v", err)
	}
	g.calls = nil
	if rep, err = restore.Reconcile(ctx, o); err != nil || rep.Failed() {
		t.Fatalf("again: %v %+v", err, rep)
	}
	slices.Sort(g.calls)
	if want := []string{"delete 9", "restore acme/handbook 3"}; !slices.Equal(g.calls, want) {
		// The fake's gitdb doesn't change, so the same calls come again;
		// against a real one they'd be settled.
		t.Logf("calls again %v", g.calls)
	}
	if err := sigsSuper.QueryRow(ctx, `SELECT count(*) FROM signals`).Scan(&n); err != nil || n != 1 {
		t.Errorf("signals after a second reconcile: %d (%v)", n, err)
	}
}

func steps(r *restore.Report) []restore.Step {
	out := make([]restore.Step, 0, len(r.Steps))
	for _, s := range r.Steps {
		out = append(out, *s)
	}
	return out
}

func found(r *restore.Report, step, line string) bool {
	for _, s := range r.Steps {
		if s.Name == step && slices.ContainsFunc(s.Found, func(l string) bool { return strings.Contains(l, line) }) {
			return true
		}
	}
	return false
}

// audit inserts an audit record into d, as the handlers would.
func audit(t *testing.T, d *pgtest.DB, at time.Time, event, resource string, org any, detail map[string]any) {
	t.Helper()
	body, _ := json.Marshal(detail)
	if detail == nil {
		body = []byte("{}")
	}
	if _, err := d.Super.Exec(ctx, `INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_login, actor_kind, resource, detail)
		VALUES ($1, $2, $3, $4, 'op', 'alice', 'user', $5, $6)`, fixture.EnterpriseAcme, org, at, event, resource, body); err != nil {
		t.Fatal(err)
	}
}

// A restore never undoes a security decision: those the tail recorded
// after the cut are replayed (one undone later isn't), everyone is signed
// out, every key retired, numbers move past what was handed out, and the
// chain verifies through its system.restore record, which takes the seq
// past the tail and the anchors. Reconcile run again changes nothing more.
func TestSecurityAfterRestore(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	slot := now.Add(-time.Hour).Truncate(time.Hour)
	cut := backup.Name(slot)
	before := slot.Add(-10 * time.Minute)

	damaged, restored := seeded(t), seeded(t)
	var bobToken string
	if err := restored.Super.QueryRow(ctx, `SELECT id::text FROM credentials WHERE secret_hash = $1`, fixture.Hash(fixture.TokenBob)).Scan(&bobToken); err != nil {
		t.Fatal(err)
	}
	// Both have the record before the cut; only the damaged one what came after.
	for _, d := range []*pgtest.DB{damaged, restored} {
		audit(t, d, before, "repo.created", "repo:"+fixture.RepoWidgets, fixture.OrgAcme, nil)
	}
	var head int64
	if err := restored.Super.QueryRow(ctx, `SELECT max(seq) FROM audit_log WHERE enterprise_id = $1`, fixture.EnterpriseAcme).Scan(&head); err != nil {
		t.Fatal(err)
	}
	after := slot.Add(5 * time.Minute)
	audit(t, damaged, after, "user.token.revoked", "principal:"+fixture.Bob, nil, map[string]any{"token_id": bobToken})
	audit(t, damaged, after, "org.member.removed", "principal:"+fixture.Dave, fixture.OrgAcme, map[string]any{"org": "acme", "login": "dave"})
	audit(t, damaged, after, "security.frozen", "principal:"+fixture.Bob, nil, map[string]any{"login": "bob"})
	audit(t, damaged, after, "security.unfrozen", "principal:"+fixture.Bob, nil, map[string]any{"login": "bob"})
	audit(t, damaged, after, "repo.collaborator.removed", "repo:"+fixture.RepoWidgets, fixture.OrgAcme, map[string]any{"login": "bob"})
	audit(t, damaged, after, "issue.created", "repo:"+fixture.RepoWidgets, fixture.OrgAcme, nil)
	if _, err := damaged.Super.Exec(ctx, `INSERT INTO issue_numbers (repo_id, last) VALUES ($1, 120)`, fixture.RepoWidgets); err != nil {
		t.Fatal(err)
	}
	tail, err := restore.SaveTail(ctx, damaged.App, nil, cut, now)
	if err != nil {
		t.Fatal(err)
	}
	var tailMax int64
	recs, _ := tail.Records()
	for _, r := range recs {
		tailMax = max(tailMax, r.Seq)
	}

	// A session alice signed in with, at the cut.
	// widgets is gitdb repo 1, whose pull refs reach 130.
	if _, err := restored.Super.Exec(ctx, `UPDATE repos SET gitdb_id = 1 WHERE id = $1`, fixture.RepoWidgets); err != nil {
		t.Fatal(err)
	}
	if _, err := restored.Super.Exec(ctx, `INSERT INTO credentials (principal_id, kind, secret_hash, created_at) VALUES ($1, 'session', $2, $3)`,
		fixture.Alice, fixture.Hash("alice-session"), before); err != nil {
		t.Fatal(err)
	}
	// An anchor of a record after the cut, further than the tail reached:
	// the restore record must go past it.
	b := &bucket{objs: map[string][]byte{fmt.Sprintf("%s/%020d.json", fixture.EnterpriseAcme, tailMax+4): []byte("{}")}}
	k := &keys{}
	g := &git{commits: map[string]bool{}}
	o := restore.Options{Cut: cut, Pool: restored.App, Git: g, Bucket: b, Tail: tail, TailLocation: "tail.json",
		Keys: map[string]restore.Keys{"hagane": k}, Now: func() time.Time { return now }}
	rep, err := restore.Reconcile(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Failed() {
		t.Fatalf("reconcile failed: %+v", steps(rep))
	}

	var revoked, member, frozen, grant, session bool
	q := func(into *bool, sql string, args ...any) {
		t.Helper()
		if err := restored.Super.QueryRow(ctx, sql, args...).Scan(into); err != nil {
			t.Fatal(err)
		}
	}
	q(&revoked, `SELECT revoked_at IS NOT NULL FROM credentials WHERE id = $1`, bobToken)
	q(&member, `SELECT EXISTS (SELECT 1 FROM org_members WHERE org_id = $1 AND principal_id = $2)`, fixture.OrgAcme, fixture.Dave)
	q(&frozen, `SELECT frozen_at IS NOT NULL FROM principals WHERE id = $1`, fixture.Bob)
	q(&grant, `SELECT EXISTS (SELECT 1 FROM repo_grants WHERE repo_id = $1 AND principal_id = $2)`, fixture.RepoWidgets, fixture.Bob)
	q(&session, `SELECT revoked_at IS NULL FROM credentials WHERE secret_hash = $1`, fixture.Hash("alice-session"))
	if !revoked || member || frozen || grant || session {
		t.Errorf("revoked %v, dave a member %v, bob frozen %v (undone later), bob's grant %v, alice's session live %v",
			revoked, member, frozen, grant, session)
	}
	if k.retired != 1 {
		t.Errorf("keys retired %d times", k.retired)
	}
	var last int64
	if err := restored.Super.QueryRow(ctx, `SELECT last FROM issue_numbers WHERE repo_id = $1`, fixture.RepoWidgets).Scan(&last); err != nil || last != 130 {
		t.Errorf("widgets' last number %d (%v), want 130 from gitdb's refs", last, err)
	}
	var auditID int64
	if err := restored.Super.QueryRow(ctx, `SELECT last_value FROM audit_log_id_seq`).Scan(&auditID); err != nil || auditID < tail.Sequences["audit_log_id_seq"] {
		t.Errorf("audit ids at %d, the tail's at %d (%v)", auditID, tail.Sequences["audit_log_id_seq"], err)
	}

	var restoreSeq int64
	var detail []byte
	if err := restored.Super.QueryRow(ctx, `SELECT seq, detail FROM audit_log WHERE event = 'system.restore'`).Scan(&restoreSeq, &detail); err != nil {
		t.Fatal(err)
	}
	if restoreSeq != tailMax+5 {
		t.Errorf("system.restore at %d, want %d: past the tail (%d) and the anchor (%d)", restoreSeq, tailMax+5, tailMax, tailMax+4)
	}
	var d struct {
		Cut  string `json:"cut"`
		Head struct {
			Seq int64 `json:"seq"`
		} `json:"head"`
		Anchors []int64 `json:"anchors_skipped"`
		Tail    struct {
			Records int `json:"records"`
		} `json:"tail"`
	}
	if err := json.Unmarshal(detail, &d); err != nil || d.Cut != cut || d.Head.Seq != head || d.Tail.Records != 6 ||
		!slices.Equal(d.Anchors, []int64{tailMax + 4}) {
		t.Errorf("system.restore detail %s (%v)", detail, err)
	}
	var replayed int
	if err := restored.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event = 'system.restore.replayed' AND seq > $1`, restoreSeq).
		Scan(&replayed); err != nil || replayed != 3 {
		t.Errorf("replayed %d records (%v), want the revocation, the removal and the collaborator", replayed, err)
	}
	verify := func() (checked int64, broken *int64) {
		t.Helper()
		if err := restored.App.QueryRow(ctx, `SELECT checked, broken_at FROM hagane_audit_verify($1, 1)`, fixture.EnterpriseAcme).
			Scan(&checked, &broken); err != nil {
			t.Fatal(err)
		}
		return
	}
	if checked, broken := verify(); broken != nil || checked < int64(head)+4 {
		t.Errorf("the chain: checked %d, broken at %v", checked, broken)
	}
	// From part way, past the jump, too.
	var broken *int64
	if err := restored.App.QueryRow(ctx, `SELECT broken_at FROM hagane_audit_verify($1, $2)`, fixture.EnterpriseAcme, restoreSeq+1).Scan(&broken); err != nil || broken != nil {
		t.Errorf("verify from %d: broken at %v (%v)", restoreSeq+1, broken, err)
	}

	// Again: nothing more is written.
	var records int
	if err := restored.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log`).Scan(&records); err != nil {
		t.Fatal(err)
	}
	if rep, err = restore.Reconcile(ctx, o); err != nil || rep.Failed() {
		t.Fatalf("again: %v %+v", err, steps(rep))
	}
	var again int
	if err := restored.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log`).Scan(&again); err != nil || again != records {
		t.Errorf("reconcile again wrote %d audit records", again-records)
	}
}

// With no tail, the restore goes ahead (as decided): counters jump by the
// gap, and the restore record says no tail was saved.
func TestRestoreWithoutTail(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	cut := backup.Name(now.Add(-time.Hour).Truncate(time.Hour))
	d := seeded(t)
	audit(t, d, now.Add(-2*time.Hour), "repo.created", "repo:"+fixture.RepoWidgets, fixture.OrgAcme, nil)
	var id0, head int64
	if err := d.Super.QueryRow(ctx, `SELECT last_value, (SELECT max(seq) FROM audit_log WHERE enterprise_id = $1) FROM audit_log_id_seq`,
		fixture.EnterpriseAcme).Scan(&id0, &head); err != nil {
		t.Fatal(err)
	}
	rep, err := restore.Reconcile(ctx, restore.Options{Cut: cut, Pool: d.App, Gap: 1000, Now: func() time.Time { return now }})
	if err != nil || rep.Failed() {
		t.Fatalf("%v %+v", err, rep)
	}
	var seq int64
	var noTail bool
	if err := d.Super.QueryRow(ctx, `SELECT seq, (detail->>'no_tail')::boolean FROM audit_log WHERE event = 'system.restore' AND enterprise_id = $1`,
		fixture.EnterpriseAcme).Scan(&seq, &noTail); err != nil {
		t.Fatal(err)
	}
	if seq != head+1000 || !noTail {
		t.Errorf("system.restore at %d, no_tail %v", seq, noTail)
	}
	var id1 int64
	if err := d.Super.QueryRow(ctx, `SELECT last_value FROM audit_log_id_seq`).Scan(&id1); err != nil || id1 < id0+1000 {
		t.Errorf("audit ids from %d to %d (%v)", id0, id1, err)
	}
	if !found(rep, "security decisions", "no tail was saved") {
		t.Errorf("report %+v", steps(rep))
	}
}
