package integration

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hyperspike/hagane/internal/codeboard/auth"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/reference"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

// fakeModules serves module versions from local directories, extracted as
// GoFetcher extracts a verified zip, and records every fetch.
type fakeModules struct {
	t     *testing.T
	dirs  map[string]string // module@version -> directory
	fail  map[string]bool
	mu    sync.Mutex
	calls []string
}

func (f *fakeModules) Fetch(ctx context.Context, modPath, version string, packages []string, _ string) (*reference.GoModule, error) {
	f.mu.Lock()
	f.calls = append(f.calls, modPath+"@"+version+" "+strings.Join(packages, ","))
	f.mu.Unlock()
	if f.fail[modPath] {
		return nil, errors.New("proxy: 410 gone")
	}
	dir, ok := f.dirs[modPath+"@"+version]
	if !ok {
		f.t.Fatalf("unexpected fetch of %s@%s", modPath, version)
	}
	m := &reference.GoModule{Path: modPath, Version: version, Hash: "h1:test", Verified: reference.VerifiedSumDB}
	return m, reference.ExtractModule(ctx, os.DirFS(dir), m, packages)
}

func writeModule(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for p, body := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestReferenceWorker: tenants' uses of a public module are fetched (only
// the packages named), ingested into the reference tier with their source,
// and resolved; a module an organization lists as private is never asked
// for; a failed fetch backs off; a use the version lacks is looked up once.
func TestReferenceWorker(t *testing.T) {
	ctx := context.Background()
	f := newGraphFixture(t)
	tier, _, err := reference.InitTier(ctx, f.db.Operator, "public-deps", "Public dependencies")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reference.NewPrivateModulesSettings(f.db.Operator).Set(ctx, nil, "acme", "github.com/acme/*"); err != nil {
		t.Fatal(err)
	}

	cobra := writeModule(t, map[string]string{
		"go.mod":     "module github.com/spf13/cobra\n\ngo 1.21\n",
		"command.go": "package cobra\n\n// Command is a command.\ntype Command struct {\n\tRunE func() error\n}\n\n// Execute runs it.\nfunc (c *Command) Execute() error { return c.RunE() }\n",
		"doc/md.go":  "package doc\n\n// GenMarkdownTree writes docs.\nfunc GenMarkdownTree() {}\n",
		// Not named by any use: never extracted.
		"zsh/zsh.go": "package zsh\n\nfunc Gen() {}\n",
		// A credential in dependency source is redacted before storing.
		"cobra.go": "package cobra\n\nconst token = \"ghp_" + strings.Repeat("A", 36) + "\"\n",
	})
	fake := &fakeModules{t: t, dirs: map[string]string{"github.com/spf13/cobra@v1.8.1": cobra}, fail: map[string]bool{"example.com/broken": true}}
	w := &reference.Worker{Pool: f.db.Reference, Fetcher: fake}

	use := func(target, pkg, version string) codegraph.ExternalRef {
		return codegraph.ExternalRef{Src: "main.go::main", Kind: "calls", Ecosystem: "go", Package: pkg, Version: version, Target: target, Line: 3}
	}
	main := goFile("main.go", []string{"main"}, nil)
	main.ExternalRefs = []codegraph.ExternalRef{
		use(".::Command.Execute", "github.com/spf13/cobra", "v1.8.1"),
		use(".::Command.RunE", "github.com/spf13/cobra", "v1.8.1"),
		use("doc::GenMarkdownTree", "github.com/spf13/cobra", "v1.8.1"),
		use(".::NoSuchThing", "github.com/spf13/cobra", "v1.8.1"),
		use(".::Secret", "github.com/acme/secret", "v1.0.0"),
		use(".::X", "example.com/broken", "v0.1.0"),
	}
	r := f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: []codegraph.File{main}})

	fetchDependencies(t, f.db)
	pass, err := w.RunOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if pass.Versions != 3 || pass.Fetched != 1 || pass.Failed != 1 || pass.Private != 1 || pass.Resolved != 3 || pass.Missed != 1 {
		t.Fatalf("first pass: %+v", pass)
	}
	if want := []string{"example.com/broken@v0.1.0 example.com/broken", "github.com/spf13/cobra@v1.8.1 github.com/spf13/cobra,github.com/spf13/cobra/doc"}; !slices.Equal(fake.calls, want) {
		t.Fatalf("fetches %v, want %v (never the private module)", fake.calls, want)
	}

	// The tenant follows its uses into the tier.
	resolved := func() []string {
		var out []string
		err := postgres.WithActorReadTx(ctx, f.pool, f.writer.Actor(), func(tx postgres.Tx) error {
			rows, err := tx.Query(ctx, `
SELECT x.target_key || ' -> ' || n.key || ' ' || x.resolved_provenance FROM code_external_refs x
JOIN code_nodes n ON n.id = x.resolved_node WHERE x.graph_id = $1`, r.GraphID)
			if err != nil {
				return err
			}
			out, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(out)
		return out
	}
	want := []string{
		".::Command.Execute -> .::Command.Execute extracted",
		".::Command.RunE -> .::Command.RunE extracted",
		"doc::GenMarkdownTree -> doc::GenMarkdownTree extracted",
	}
	if got := resolved(); !slices.Equal(got, want) {
		t.Fatalf("resolved: %v, want %v", got, want)
	}

	// Another organization reads the public graph and its source, redacted.
	globexOwner := newPrincipal(t, f.db.Admin, "Globex owner")
	if _, err := f.admin.CreateOrganization(ctx, globexOwner.ID, "globex", "Globex"); err != nil {
		t.Fatal(err)
	}
	outsider := f.member(t, "Globex reader", "globex", memory.RoleReader, false)
	var source string
	if err := postgres.WithActorReadTx(ctx, f.pool, outsider.Actor(), func(tx postgres.Tx) error {
		return tx.QueryRow(ctx, `
SELECT convert_from(b.content, 'UTF8') FROM code_nodes n
JOIN code_blobs b ON b.scope_id = n.scope_id AND encode(b.sha256, 'hex') = n.attrs->>'blob'
WHERE n.org_id = $1 AND n.key = 'cobra.go'`, tier.OrgID).Scan(&source)
	}); err != nil {
		t.Fatalf("public source as another organization: %v", err)
	}
	if strings.Contains(source, "ghp_AAAA") || !strings.Contains(source, "package cobra") {
		t.Errorf("stored dependency source not redacted: %q", source)
	}
	var zsh int
	if err := f.db.Admin.QueryRow(ctx, `SELECT count(*) FROM code_nodes WHERE org_id = $1 AND key LIKE 'zsh%'`, tier.OrgID).Scan(&zsh); err != nil || zsh != 0 {
		t.Errorf("a package no use names was extracted: %d %v", zsh, err)
	}

	// Nothing new: no fetch, the missed use is not looked up again, the
	// failed module waits out its back-off.
	fake.calls = nil
	fetchDependencies(t, f.db)
	pass, err = w.RunOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if pass.Fetched != 0 || pass.Deferred != 1 || pass.Private != 1 || len(fake.calls) != 0 {
		t.Fatalf("second pass: %+v, fetches %v", pass, fake.calls)
	}

	// The tenant's next commit uses another package: the version's graph
	// grows, earlier resolutions survive, and the use missed before is
	// looked up again (and still missed).
	main.ExternalRefs = append(main.ExternalRefs, use(".::Gen", "github.com/spf13/cobra", "v1.8.1"))
	main.ExternalRefs[len(main.ExternalRefs)-1].Target = "zsh::Gen"
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c2, BaseCommit: c1, Files: []codegraph.File{main}})
	fetchDependencies(t, f.db)
	pass, err = w.RunOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if pass.Fetched != 1 || pass.Resolved != 4 || pass.Missed != 1 {
		t.Fatalf("third pass: %+v", pass)
	}
	if got := fake.calls; len(got) != 1 || !strings.HasSuffix(got[0], "github.com/spf13/cobra,github.com/spf13/cobra/doc,github.com/spf13/cobra/zsh") {
		t.Fatalf("third pass fetches %v", got)
	}
	if got := resolved(); len(got) != 4 {
		t.Fatalf("resolved after the graph grew: %v", got)
	}

	// The private module's name was never written anywhere the worker
	// records.
	var n int
	if err := f.db.Admin.QueryRow(ctx, `SELECT count(*) FROM reference_fetches WHERE package LIKE 'github.com/acme/%'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("private module recorded in reference_fetches: %d %v", n, err)
	}
	var status string
	var attempts int32
	if err := f.db.Admin.QueryRow(ctx, `SELECT status, attempts FROM reference_fetches WHERE package = 'example.com/broken'`).Scan(&status, &attempts); err != nil ||
		status != "failed" || attempts != 1 {
		t.Errorf("broken module's fetch state: %s %d %v", status, attempts, err)
	}
}

// TestReferenceSumDBState: the signed tree is swapped only from the value
// read, so two workers cannot roll it back, and the first write, from the
// empty value read, inserts it.
func TestReferenceSumDBState(t *testing.T) {
	f := newGraphFixture(t)
	st := reference.DBTreeState{Pool: f.db.Reference}
	if v, err := st.Read("sum.golang.org/latest"); err != nil || v != nil {
		t.Fatalf("empty read: %q %v", v, err)
	}
	// sumdb's client passes back what ReadConfig gave it: an empty value,
	// not nil, before the first write. That must insert; an update of no
	// row was a write conflict the client retried forever.
	if err := st.Swap("sum.golang.org/latest", []byte{}, []byte("tree 1")); err != nil {
		t.Fatal(err)
	}
	if err := st.Swap("sum.golang.org/latest", nil, []byte("tree 0")); err == nil {
		t.Error("a second first write succeeded")
	}
	if err := st.Swap("sum.golang.org/latest", []byte("stale"), []byte("tree 2")); err == nil {
		t.Error("a swap from a stale value succeeded")
	}
	if err := st.Swap("sum.golang.org/latest", []byte("tree 1"), []byte("tree 2")); err != nil {
		t.Fatal(err)
	}
	if v, _ := st.Read("sum.golang.org/latest"); string(v) != "tree 2" {
		t.Errorf("read %q", v)
	}
}

// TestDependencyGraphTools: after the reference worker resolves a tenant's
// uses, graph_node lists them with the dependency's nodes, graph_node and
// graph_source open the dependency's graph by name for anyone, used_by
// shows only the caller's own code, and results carry the third-party
// notice.
func TestDependencyGraphTools(t *testing.T) {
	ctx := context.Background()
	e := newGraphEnv(t, 0)
	if _, _, err := reference.InitTier(ctx, e.db.Operator, "public-deps", "Public dependencies"); err != nil {
		t.Fatal(err)
	}
	cobra := writeModule(t, map[string]string{
		"go.mod":     "module github.com/spf13/cobra\n\ngo 1.21\n",
		"command.go": "package cobra\n\n// Command is a command.\ntype Command struct {\n\tRunE func() error\n}\n\n// Execute runs it.\nfunc (c *Command) Execute() error { return c.RunE() }\n",
	})
	writer := e.member(t, "Dep writer", "acme/platform/payments", memory.RoleWriter, false)
	main := goFile("main.go", []string{"main"}, nil)
	main.ExternalRefs = []codegraph.ExternalRef{{Src: "main.go::main", Kind: "calls", Ecosystem: "go", Package: "github.com/spf13/cobra",
		Version: "v1.8.1", Target: ".::Command.Execute", Line: 3}}
	if _, err := codegraph.NewService(e.pool, e.svc).Ingest(ctx, writer, codegraph.IngestInput{Scope: "acme/platform/payments",
		Repo: "app", Ref: "main", Commit: c1, Full: true, Extractor: "codeboard/1", Files: []codegraph.File{main}}); err != nil {
		t.Fatal(err)
	}
	w := &reference.Worker{Pool: e.db.Reference, Fetcher: &fakeModules{t: t, dirs: map[string]string{"github.com/spf13/cobra@v1.8.1": cobra}}}
	fetchDependencies(t, e.db)
	if pass, err := w.RunOnce(ctx); err != nil || pass.Resolved != 1 {
		t.Fatalf("worker: %+v %v", pass, err)
	}

	connect := func(p memory.Principal) *mcpSession {
		tok, err := auth.NewPATs(e.db.Admin).Issue(ctx, p.ID, "test", 0)
		if err != nil {
			t.Fatal(err)
		}
		cs, err := (&mcpEnv{url: e.url + "/mcp", tr: e.tree}).connect(t, tok.Secret, "")
		if err != nil {
			t.Fatal(err)
		}
		return &mcpSession{t: t, cs: cs}
	}
	mine := connect(writer)
	globexOwner := newPrincipal(t, e.db.Admin, "Globex owner")
	if _, err := e.admin.CreateOrganization(ctx, globexOwner.ID, "globex", "Globex"); err != nil {
		t.Fatal(err)
	}
	theirs := connect(e.member(t, "Globex reader", "globex", memory.RoleReader, false))
	const dep = "go:github.com/spf13/cobra@v1.8.1"

	// The tenant's node lists its use, resolved, and the notice says the
	// resolved text is third-party.
	out := mine.ok("graph_node", map[string]any{"scope": "acme/platform/payments", "repo": "app", "node": "main.go::main"})
	uses := decode[[]codegraph.ExternalUse](t, out["external_uses"])
	if len(uses) != 1 || uses[0].Dependency != dep || uses[0].Resolved == nil || uses[0].Resolved.Key != ".::Command.Execute" ||
		uses[0].Provenance != "extracted" {
		t.Fatalf("external_uses: %+v", uses)
	}
	if n, _ := out["notice"].(string); !strings.Contains(n, "THIRD-PARTY") {
		t.Errorf("notice without the third-party warning: %q", n)
	}

	// The dependency's graph opens by name, for another organization too.
	for name, s := range map[string]*mcpSession{"owner": mine, "other organization": theirs} {
		out := s.ok("graph_node", map[string]any{"dependency": dep, "node": ".::Command.Execute", "include_source": true})
		gr := decode[codegraph.Graph](t, out["graph"])
		node := decode[codegraph.NodeView](t, out["node"])
		if !gr.ThirdParty || gr.Dependency != "go:github.com/spf13/cobra@v1.8.1" || node.Source == nil ||
			!strings.Contains(node.Source.Text, "func (c *Command) Execute()") {
			t.Errorf("%s: graph_node on the dependency: %+v %+v", name, gr, node)
		}
		users := decode[[]codegraph.ExternalUser](t, out["used_by"])
		switch {
		case name == "owner" && (len(users) != 1 || users[0].Node.Key != "main.go::main" || users[0].Repo != "app"):
			t.Errorf("owner's used_by: %+v", users)
		case name != "owner" && len(users) != 0:
			t.Errorf("another organization sees who uses the dependency: %+v", users)
		}
		src := s.ok("graph_source", map[string]any{"dependency": dep, "node": ".::Command"})
		st := decode[codegraph.SourceText](t, src["source"])
		if !strings.Contains(st.Text, "type Command struct") {
			t.Errorf("%s: graph_source on the dependency: %+v", name, st)
		}
		if n, _ := src["notice"].(string); !strings.Contains(n, "THIRD-PARTY") {
			t.Errorf("%s: graph_source notice: %q", name, n)
		}
	}

	// The other graph tools take dependency too.
	found := decode[[]codegraph.NodeView](t, theirs.ok("graph_find", map[string]any{"dependency": dep, "query": "Execute"})["nodes"])
	if len(found) == 0 || found[0].Key != ".::Command.Execute" {
		t.Errorf("graph_find in the dependency: %+v", found)
	}
	nb := theirs.ok("graph_neighbors", map[string]any{"dependency": dep, "node": ".::Command", "direction": "out"})
	if n, _ := nb["notice"].(string); !strings.Contains(n, "THIRD-PARTY") || nb["neighbors"] == nil && nb["outgoing"] == nil {
		t.Errorf("graph_neighbors in the dependency: %v", nb)
	}
	q := theirs.ok("graph_query", map[string]any{"dependency": dep, "query": "how does a command execute", "snippets": true})
	if r, _ := json.Marshal(q["result"]); !strings.Contains(string(r), "Command.Execute") {
		t.Errorf("graph_query in the dependency: %s", r)
	}
	st := decode[codegraph.Stats](t, theirs.ok("graph_stats", map[string]any{"dependency": dep})["stats"])
	if len(st.Nodes) == 0 {
		t.Errorf("graph_stats in the dependency: %+v", st)
	}
	if bad, isErr := call(t, theirs.cs, "graph_grep", map[string]any{"dependency": dep, "pattern": "Execute"}); !isErr || errCode(bad) != "invalid_argument" {
		t.Errorf("graph_grep in a dependency: %v", bad)
	}

	// A version not fetched says what is there.
	bad, isErr := call(t, mine.cs, "graph_node", map[string]any{"dependency": "go:github.com/spf13/cobra@v9.9.9", "node": ".::Command"})
	if msg, _ := bad["error"].(map[string]any)["message"].(string); !isErr || errCode(bad) != "not_found" || !strings.Contains(msg, "v1.8.1") {
		t.Errorf("unfetched version: %v", bad)
	}
	if bad, isErr := call(t, mine.cs, "graph_source", map[string]any{"dependency": "cobra", "node": "x"}); !isErr || errCode(bad) != "invalid_argument" {
		t.Errorf("malformed dependency: %v", bad)
	}
}

type mcpSession struct {
	t  *testing.T
	cs *mcp.ClientSession
}

func (s *mcpSession) ok(name string, args map[string]any) map[string]any {
	s.t.Helper()
	out, isErr := call(s.t, s.cs, name, args)
	if isErr {
		s.t.Fatalf("%s %v: %v", name, args, out)
	}
	return out
}

func decode[T any](t *testing.T, v any) T {
	t.Helper()
	var out T
	b, _ := json.Marshal(v)
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("decode %T: %v", out, err)
	}
	return out
}

// fetchDependencies turns fetching dependencies on for every repository
// the tests have ingested so far (migration 00047: off by default), as a
// maintainer would for each.
func fetchDependencies(t *testing.T, d *testdb.DB) {
	t.Helper()
	if _, err := d.Admin.Exec(context.Background(),
		`UPDATE code_repos SET fetch_dependencies = true WHERE org_id IS DISTINCT FROM cb_reference_org()`); err != nil {
		t.Fatal(err)
	}
}
