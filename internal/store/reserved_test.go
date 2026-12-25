package store_test

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

// TestReservedNames: a top-level path can't be an org's or a user's name,
// or /:owner would never reach them. Every path the SPA routes at the top
// level (web/src/router.ts), every file it serves from its root, and
// every mount of the server's must be reserved in namespaces. Adding a
// top-level page without a migration reserving its name fails here.
func TestReservedNames(t *testing.T) {
	d := pgtest.Shared(t).NewDB(t)
	rows, err := d.Super.Query(ctx, `SELECT name FROM namespaces WHERE kind = 'reserved'`)
	if err != nil {
		t.Fatal(err)
	}
	reserved := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		reserved[n] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	want := map[string]string{}
	router, err := os.ReadFile("../../web/src/router.ts")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`path: "/([A-Za-z0-9._-]+)`).FindAllSubmatch(router, -1) {
		want[strings.ToLower(string(m[1]))] = "web/src/router.ts"
	}
	public, err := os.ReadDir("../../web/public")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range public {
		want[strings.ToLower(f.Name())] = "web/public"
	}
	want["index.html"] = "the SPA's page"
	want["assets"] = "the SPA's build output"
	// cmd/hagane's mux: keep in step with it.
	for _, p := range []string{"/api/", actions.Prefix, actions.ArtifactPath, "/login/", "/logout", "/scim/v2", "/mcp", "/unsubscribe/", "/v2/", "/compat/", "/oauth/token"} {
		want[strings.SplitN(strings.TrimPrefix(p, "/"), "/", 2)[0]] = "cmd/hagane's mux"
	}
	if len(want) < 10 {
		t.Fatalf("found only %v: has router.ts changed shape?", want)
	}
	for n, from := range want {
		if !reserved[n] {
			t.Errorf("%q (%s) is a top-level path, but no migration reserves it in namespaces", n, from)
		}
	}
}
