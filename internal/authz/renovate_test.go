package authz_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestRenovate runs stock Renovate (HAGANE_TEST_RENOVATE is its image, such
// as renovate/renovate:latest) against the compatible API: it opens a pull
// request, updates it, keeps its dashboard and merges. What it updates is
// another repo's release, so it needs nothing from the internet.
func TestRenovate(t *testing.T) {
	t.Parallel()
	image := os.Getenv("HAGANE_TEST_RENOVATE")
	if image == "" {
		t.Skip("HAGANE_TEST_RENOVATE isn't set")
	}
	ctx := context.Background()
	st := giteaStack(t)
	native := st.client(t, fixture.TokenAlice)
	alice := tool{t, st.ts.URL, fixture.TokenAlice}
	for _, name := range []string{"app", "tools"} {
		c, _ := native.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
			Name: name, AutoInit: ptr(true), Visibility: ptr(client.Private)})
		if c.StatusCode() != 201 {
			t.Fatalf("create %s: %d %s", name, c.StatusCode(), c.Body)
		}
	}
	release := func(v string) {
		t.Helper()
		alice.call(201, "POST", "/repos/acme/tools/releases", map[string]any{"tag_name": v, "target_commitish": "main", "name": v, "body": "Notes of " + v})
	}
	release("1.0.0")
	release("1.1.0")
	registry := st.ts.URL + "/compat/gitea"
	config, _ := json.Marshal(map[string]any{
		"extends": []string{":dependencyDashboard"}, "labels": []string{"deps"}, "enabledManagers": []string{"custom.regex"}, "prHourlyLimit": 0,
		"customManagers": []any{map[string]any{"customType": "regex", "managerFilePatterns": []string{"/^versions.txt$/"},
			"matchStrings": []string{`tools=(?<currentValue>\S+)`}, "depNameTemplate": "acme/tools", "datasourceTemplate": "gitea-releases",
			"registryUrlTemplate": registry}},
	})
	files, _ := json.Marshal(map[string]any{"branch": "main", "message": "set up", "changes": []any{
		map[string]any{"action": "create", "path": "versions.txt", "content": "tools=1.0.0\n"},
		map[string]any{"action": "create", "path": "renovate.json", "content": string(config)}}})
	if r, err := native.CommitFilesWithBodyWithResponse(ctx, "acme", "app", "application/json", bytes.NewReader(files)); err != nil || r.StatusCode() != 201 {
		t.Fatalf("commit: %v %s", err, r.Body)
	}
	if l, err := native.CreateLabelWithResponse(ctx, "acme", "app", client.CreateLabel{Name: "deps", Color: "00ff00"}); err != nil || l.StatusCode() != 201 {
		t.Fatalf("label: %v %s", err, l.Body)
	}

	// Hagane listens on this machine's loopback, and so does its URL: a
	// relay in the container has the same address there.
	u, _ := url.Parse(st.ts.URL)
	relay := fmt.Sprintf(`node -e 'require("net").createServer(c=>{const s=require("net").connect(%s,"host.docker.internal");c.pipe(s).pipe(c);c.on("error",()=>s.destroy());s.on("error",()=>c.destroy())}).listen(%[1]s,"127.0.0.1")' & sleep 1; exec renovate`, u.Port())
	run := func(env ...string) {
		t.Helper()
		args := []string{"run", "--rm", "--add-host", "host.docker.internal:host-gateway", "--entrypoint", "bash"}
		rules, _ := json.Marshal([]any{map[string]any{"matchHost": registry, "token": fixture.TokenAlice}})
		for _, e := range append([]string{"RENOVATE_PLATFORM=gitea", "RENOVATE_ENDPOINT=" + registry + "/api/v1/", "RENOVATE_TOKEN=" + fixture.TokenAlice,
			"RENOVATE_REPOSITORIES=acme/app", "RENOVATE_HOST_RULES=" + string(rules), "RENOVATE_GIT_AUTHOR=Renovate <renovate@example.com>", "LOG_LEVEL=debug"}, env...) {
			args = append(args, "-e", e)
		}
		out, err := exec.Command("docker", append(args, image, "-c", relay)...).CombinedOutput()
		if f := os.Getenv("HAGANE_TEST_RENOVATE_LOG"); f != "" {
			if w, err := os.OpenFile(f, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
				_, _ = w.Write(out)
				_ = w.Close()
			}
		}
		if err != nil {
			t.Fatalf("renovate: %v\n%s", err, out[max(0, len(out)-4000):])
		}
		for l := range strings.Lines(string(out)) {
			if strings.HasPrefix(l, "ERROR") || strings.HasPrefix(strings.TrimSpace(l), "WARN") {
				t.Logf("renovate: %s", l)
			}
		}
	}
	const R = "/repos/acme/app"
	version := func(ref string) string {
		t.Helper()
		f := alice.call(200, "GET", R+"/contents/versions.txt?ref="+url.QueryEscape(ref), nil)
		b, _ := base64.StdEncoding.DecodeString(fmt.Sprint(dig(f, "content")))
		return strings.TrimSpace(string(b))
	}

	run()
	ps := alice.call(200, "GET", R+"/pulls?state=open", nil).([]any)
	if len(ps) != 1 {
		t.Fatalf("%d pull requests", len(ps))
	}
	n := fmt.Sprintf("%.0f", dig(ps, 0, "number"))
	head := fmt.Sprint(dig(ps, 0, "head", "ref"))
	eq(t, "label", dig(ps, 0, "labels", 0, "name"), "deps")
	eq(t, "proposed", version(head), "tools=1.1.0")
	is := alice.call(200, "GET", R+"/issues?state=open&type=issues", nil).([]any)
	if len(is) != 1 || dig(is, 0, "title") != "Dependency Dashboard" {
		t.Fatalf("dashboard: %v", is)
	}

	// A newer one: the same pull request and the same dashboard.
	release("1.2.0")
	run()
	ps = alice.call(200, "GET", R+"/pulls?state=all", nil).([]any)
	if len(ps) != 1 {
		t.Fatalf("%d pull requests after an update", len(ps))
	}
	eq(t, "updated", version(head), "tools=1.2.0")
	if title := fmt.Sprint(dig(ps, 0, "title")); !strings.Contains(title, "1.2.0") {
		t.Errorf("title %q", title)
	}
	eq(t, "one dashboard", len(alice.call(200, "GET", R+"/issues?state=all&type=issues", nil).([]any)), 1)

	// It merges what it may.
	run("RENOVATE_AUTOMERGE=true", "RENOVATE_IGNORE_TESTS=true", "RENOVATE_PLATFORM_AUTOMERGE=false")
	eq(t, "merged", dig(alice.call(200, "GET", R+"/pulls/"+n, nil), "merged"), true)
	eq(t, "main", version("main"), "tools=1.2.0")

	// Or has Hagane merge it.
	release("1.3.0")
	run("RENOVATE_AUTOMERGE=true", "RENOVATE_PLATFORM_AUTOMERGE=true")
	var state string
	if err := st.db.Super.QueryRow(ctx, `SELECT CASE WHEN p.merged_at IS NOT NULL THEN 'merged' WHEN EXISTS (SELECT FROM pull_auto_merges a WHERE a.issue_id = p.issue_id) THEN 'waiting' ELSE 'neither' END
		FROM pulls p JOIN issues i ON i.id = p.issue_id JOIN repos r ON r.id = i.repo_id WHERE r.name = 'app' ORDER BY i.number DESC LIMIT 1`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state == "neither" {
		t.Error("Renovate didn't have Hagane merge it")
	}
	t.Logf("the last one: %s", state)
}
