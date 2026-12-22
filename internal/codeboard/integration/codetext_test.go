package integration

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

// TestCodeText: a branch's indexed text (migration 00062) is searched for
// a caller only in the repos they can read, in the order the branches are
// named, and written only by a caller who may write the repo. Contents
// two branches share are stored once, and go when neither holds them.
func TestCodeText(t *testing.T) {
	d := testdb.NewDB(t)
	svc := codegraph.NewService(d.App)
	ctx := context.Background()
	a, b := uuid.New(), uuid.New()
	writer := func(repo uuid.UUID) access.Caller {
		return access.Caller{ID: uuid.New(), Kind: "service", Grants: access.Grants{WriteRepos: []uuid.UUID{repo}}}
	}
	reader := func(repos ...uuid.UUID) access.Caller {
		return access.Caller{ID: uuid.New(), Kind: "user", Grants: access.Grants{ReadRepos: repos}}
	}
	files := func(m map[string]string) fstest.MapFS {
		fs := fstest.MapFS{}
		for k, v := range m {
			fs[k] = &fstest.MapFile{Data: []byte(v)}
		}
		return fs
	}
	index := func(repo uuid.UUID, ref, commit string, m map[string]string) int {
		t.Helper()
		n, err := svc.IndexText(ctx, writer(repo), repo, ref, commit, files(m))
		if err != nil {
			t.Fatalf("index %s: %v", ref, err)
		}
		return n
	}
	if n := index(a, "main", "c1", map[string]string{
		"a.go":       "package a\n\nfunc Clean() {}\n",
		"shared.txt": "the same in both\n",
		"image.png":  "\x89PNG\x00\x00",
		"latin1.txt": "caf\xe9 clean",
	}); n != 2 {
		t.Fatalf("indexed %d files of a, want 2 (no binary, no invalid UTF-8)", n)
	}
	index(b, "main", "c2", map[string]string{"b.go": "package b\n\n// clean up\n", "shared.txt": "the same in both\n"})

	search := func(c access.Caller, refs []codegraph.TextRef, in codegraph.GrepInput) []string {
		t.Helper()
		fs, err := svc.SearchText(ctx, c, refs, in, 100)
		if err != nil {
			t.Fatalf("search %+v: %v", in, err)
		}
		out := []string{}
		for _, f := range fs {
			out = append(out, fmt.Sprintf("%d %s@%s %s", f.Ord, f.Ref.Ref, f.Ref.Commit, f.Path))
		}
		return out
	}
	ab := []codegraph.TextRef{{RepoID: a, Ref: "main"}, {RepoID: b, Ref: "main"}}
	ba := []codegraph.TextRef{{RepoID: b, Ref: "main"}, {RepoID: a, Ref: "main"}}
	for _, c := range []struct {
		what string
		who  access.Caller
		refs []codegraph.TextRef
		in   codegraph.GrepInput
		want []string
	}{
		{"both, in order", reader(a, b), ab, codegraph.GrepInput{Pattern: "clean"}, []string{"0 main@c1 a.go", "1 main@c2 b.go"}},
		{"the other order", reader(a, b), ba, codegraph.GrepInput{Pattern: "clean"}, []string{"0 main@c2 b.go", "1 main@c1 a.go"}},
		{"only what's readable", reader(a), ab, codegraph.GrepInput{Pattern: "clean"}, []string{"0 main@c1 a.go"}},
		{"nothing readable", reader(), ab, codegraph.GrepInput{Pattern: "clean"}, []string{}},
		{"a writer reads", writer(b), ab, codegraph.GrepInput{Pattern: "clean"}, []string{"1 main@c2 b.go"}},
		{"case", reader(a, b), ab, codegraph.GrepInput{Pattern: "Clean", CaseSensitive: true}, []string{"0 main@c1 a.go"}},
		{"a regex within lines", reader(a, b), ab, codegraph.GrepInput{Pattern: "^func Cl", Regex: true}, []string{"0 main@c1 a.go"}},
		{"a regex's own options", reader(a, b), ab, codegraph.GrepInput{Pattern: "(?i)^FUNC cl", Regex: true, CaseSensitive: true}, []string{"0 main@c1 a.go"}},
		{"a literal's wildcards are literal", reader(a, b), ab, codegraph.GrepInput{Pattern: "cl%n"}, []string{}},
		{"a path", reader(a, b), ab, codegraph.GrepInput{Pattern: "same", PathPrefix: "shared"}, []string{"0 main@c1 shared.txt", "1 main@c2 shared.txt"}},
		{"another branch", reader(a, b), []codegraph.TextRef{{RepoID: a, Ref: "dev"}}, codegraph.GrepInput{Pattern: "clean"}, []string{}},
	} {
		if got := search(c.who, c.refs, c.in); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.what, got, c.want)
		}
	}

	refs, err := svc.TextRefs(ctx, reader(a), append(ab, codegraph.TextRef{RepoID: a, Ref: "dev"}))
	if err != nil || len(refs) != 1 || refs[0] != (codegraph.TextRef{RepoID: a, Ref: "main", Commit: "c1"}) {
		t.Fatalf("text refs a can read: %+v, %v", refs, err)
	}

	// Writing needs write access, in Go and in the database.
	if _, err := svc.IndexText(ctx, writer(b), a, "main", "c9", files(nil)); !errors.Is(err, access.ErrForbidden) {
		t.Fatalf("b's writer indexing a: %v", err)
	}
	err = postgres.WithActorTx(ctx, d.App, reader(a).Actor(), func(tx postgres.Tx) error {
		return tx.Q.BeginCodeText(ctx, db.BeginCodeTextParams{RepoID: a, Ref: "main", Commit: "c9"})
	})
	if pe := (*pgconn.PgError)(nil); !errors.As(err, &pe) || pe.Code != "42501" {
		t.Fatalf("a reader indexing a in the database: %v", err)
	}
	var direct int
	err = postgres.WithActorTx(ctx, d.App, reader(a).Actor(), func(tx postgres.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM code_text_blobs`).Scan(&direct)
	})
	if pe := (*pgconn.PgError)(nil); !errors.As(err, &pe) || pe.Code != "42501" {
		t.Fatalf("the app role reading code_text_blobs itself: %v, %d", err, direct)
	}

	blobs := func() int {
		t.Helper()
		var n int
		if err := d.Admin.QueryRow(ctx, `SELECT count(*) FROM code_text_blobs`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := blobs(); n != 3 {
		t.Fatalf("%d blobs, want 3: a.go, b.go and shared.txt once", n)
	}
	// Re-indexing a without the shared file keeps it, as b holds it; then
	// dropping b's text drops it and b.go.
	index(a, "main", "c3", map[string]string{"a.go": "package a\n\nfunc Clean() {}\n"})
	if n := blobs(); n != 3 {
		t.Fatalf("%d blobs after re-indexing a, want 3", n)
	}
	if got := search(reader(a, b), ab, codegraph.GrepInput{Pattern: "same"}); !slices.Equal(got, []string{"1 main@c2 shared.txt"}) {
		t.Fatalf("after re-indexing a: %q", got)
	}
	if err := svc.DropText(ctx, writer(b), b, "main"); err != nil {
		t.Fatal(err)
	}
	if n := blobs(); n != 1 {
		t.Fatalf("%d blobs after dropping b, want 1 (a.go)", n)
	}
	if refs, _ := svc.TextRefs(ctx, reader(a, b), ab); len(refs) != 1 || refs[0].Commit != "c3" {
		t.Fatalf("text refs after the drop: %+v", refs)
	}
}

// TestCodeTextUsesTrigrams: with many files, a search reads the blobs the
// trigram index says could match, not every one. The files are a
// kilobyte or two each, as source is; a table of tiny rows is scanned.
func TestCodeTextUsesTrigrams(t *testing.T) {
	d := testdb.NewDB(t)
	ctx := context.Background()
	if _, err := d.Admin.Exec(ctx, `INSERT INTO code_text_blobs (sha256, content)
		SELECT sha256(convert_to(c, 'UTF8')), c FROM (SELECT 'package p' || i || E'\nfunc F' || i || '() {\n' || repeat(E'\treturn ' || md5(i::text) || E'\n', 40) || '}' AS c
		FROM generate_series(1, 20000) i) s`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Admin.Exec(ctx, `ANALYZE code_text_blobs`); err != nil {
		t.Fatal(err)
	}
	for _, where := range []string{`content ILIKE '%needleinhay%'`, `content LIKE '%needleinhay%'`, `content ~* '(?n)^func needle'`} {
		rows, err := d.Admin.Query(ctx, `EXPLAIN SELECT sha256 FROM code_text_blobs WHERE `+where)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, line)
		}
		if !strings.Contains(strings.Join(plan, "\n"), "code_text_blobs_trgm") {
			t.Errorf("%s doesn't use the trigram index:\n%s", where, strings.Join(plan, "\n"))
		}
	}
}

// TestCodeTextScale times a search across many repos' text (Hagane's
// docs/design/search.md §5). It runs only with HAGANE_SEARCH_SCALE=1:
// 2,000 repos of 50 files, a kilobyte or two each, a fifth of them alike.
func TestCodeTextScale(t *testing.T) {
	if os.Getenv("HAGANE_SEARCH_SCALE") == "" {
		t.Skip("HAGANE_SEARCH_SCALE=1 runs it")
	}
	d := testdb.NewDB(t)
	ctx := context.Background()
	const repos, files = 2000, 50
	start := time.Now()
	for _, sql := range []string{
		`INSERT INTO code_text_refs (repo_id, ref, commit)
		 SELECT ('00000000-0000-4000-8000-' || lpad(to_hex(r), 12, '0'))::uuid, 'main', 'c' || r FROM generate_series(1, ` + strconv.Itoa(repos) + `) r`,
		// A fifth of each repo's files are the same in every repo (vendored
		// code, licences): stored once.
		`INSERT INTO code_text_blobs (sha256, content)
		 SELECT sha256(convert_to(c, 'UTF8')), c FROM (
		   SELECT DISTINCT CASE WHEN f <= 10 THEN 'package vendor' || f || E'\n' || repeat(E'\tshared ' || md5(f::text) || E'\n', 40)
		     ELSE 'package p' || r || '_' || f || E'\nfunc Handle' || r || '_' || f || E'() {\n' ||
		          repeat(E'\treturn ' || md5((r * 100 + f)::text) || E'\n', 40) ||
		          CASE WHEN (r * 100 + f) % 997 = 0 THEN E'\t// zanzibar\n' ELSE '' END || '}' END AS c
		   FROM generate_series(1, ` + strconv.Itoa(repos) + `) r, generate_series(1, ` + strconv.Itoa(files) + `) f) s`,
		`INSERT INTO code_text_files (repo_id, ref, path, sha256)
		 SELECT ('00000000-0000-4000-8000-' || lpad(to_hex(r), 12, '0'))::uuid, 'main', 'pkg/f' || f || '.go',
		   sha256(convert_to(CASE WHEN f <= 10 THEN 'package vendor' || f || E'\n' || repeat(E'\tshared ' || md5(f::text) || E'\n', 40)
		     ELSE 'package p' || r || '_' || f || E'\nfunc Handle' || r || '_' || f || E'() {\n' ||
		          repeat(E'\treturn ' || md5((r * 100 + f)::text) || E'\n', 40) ||
		          CASE WHEN (r * 100 + f) % 997 = 0 THEN E'\t// zanzibar\n' ELSE '' END || '}' END, 'UTF8'))
		 FROM generate_series(1, ` + strconv.Itoa(repos) + `) r, generate_series(1, ` + strconv.Itoa(files) + `) f`,
		`ANALYZE code_text_blobs`, `ANALYZE code_text_files`, `ANALYZE code_text_refs`,
	} {
		if _, err := d.Admin.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("seeded %d repos, %d files in %s", repos, repos*files, time.Since(start).Round(time.Millisecond))
	svc := codegraph.NewService(d.App)
	all := make([]uuid.UUID, repos)
	refs := make([]codegraph.TextRef, repos)
	for i := range all {
		all[i] = uuid.MustParse(fmt.Sprintf("00000000-0000-4000-8000-%012x", i+1))
		refs[i] = codegraph.TextRef{RepoID: all[i], Ref: "main"}
	}
	for _, c := range []struct {
		what  string
		in    codegraph.GrepInput
		repos int
	}{
		{"rare word, every repo", codegraph.GrepInput{Pattern: "zanzibar"}, repos},
		{"rare word, 100 repos", codegraph.GrepInput{Pattern: "zanzibar"}, 100},
		{"one function", codegraph.GrepInput{Pattern: "Handle1234_17"}, repos},
		{"regex", codegraph.GrepInput{Pattern: `^func Handle12\d\d_17\(`, Regex: true}, repos},
		{"common word (500 files)", codegraph.GrepInput{Pattern: "return"}, repos},
	} {
		start := time.Now()
		fs, err := svc.SearchText(ctx, access.Caller{ID: uuid.New(), Kind: "user", Grants: access.Grants{ReadRepos: all[:c.repos]}},
			refs[:c.repos], c.in, 500)
		if err != nil {
			t.Fatalf("%s: %v", c.what, err)
		}
		t.Logf("%-26s %5d repos %4d files %8s", c.what, c.repos, len(fs), time.Since(start).Round(time.Millisecond))
	}
}
