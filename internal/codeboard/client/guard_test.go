package client

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func TestShellCommands(t *testing.T) {
	for cmd, want := range map[string][][]string{
		`grep -rn "a | b" src && cat x.go`:  {{"grep", "-rn", "a | b", "src"}, {"cat", "x.go"}},
		"cat <<'EOF' > f\ngrep x\nEOF\nls":  {{"cat", ">", "f"}, {"ls"}},
		"echo 'rg secret' # cat y.go":       {{"echo", "rg secret"}},
		"FOO=1 sudo rg -i pat; (cd a; ls)":  {{"FOO=1", "sudo", "rg", "-i", "pat"}, {"cd", "a"}, {"ls"}},
		`sed -n '1,20p' "a b.go" | head -5`: {{"sed", "-n", "1,20p", "a b.go"}, {"head", "-5"}},
	} {
		got := shellCommands(cmd)
		if len(got) != len(want) {
			t.Errorf("%q: %q", cmd, got)
			continue
		}
		for i := range got {
			if !slices.Equal(got[i], want[i]) {
				t.Errorf("%q: %q, want %q", cmd, got, want)
			}
		}
	}
}

func toolCall(tool string, input map[string]any) GuardInput {
	b, _ := json.Marshal(input)
	return GuardInput{SessionID: "s1", HookEventName: "PreToolUse", Cwd: "/repo", ToolName: tool, ToolInput: b}
}

func TestClassify(t *testing.T) {
	for _, c := range []struct {
		in   GuardInput
		want action
		ok   bool
	}{
		{toolCall("Read", map[string]any{"file_path": "/repo/a/b.go"}), action{read: true, target: "a/b.go"}, true},
		{toolCall("Read", map[string]any{"file_path": "/elsewhere/b.go"}), action{}, false},
		{toolCall("Read", map[string]any{"file_path": "/repo/.git/config"}), action{}, false},
		{toolCall("Grep", map[string]any{"pattern": "Ingest"}), action{pattern: "Ingest"}, true},
		{toolCall("Grep", map[string]any{"pattern": "x", "path": "/tmp"}), action{}, false},
		{toolCall("Glob", map[string]any{"pattern": "**/*.go"}), action{pattern: "**/*.go"}, true},
		{toolCall("Glob", map[string]any{"pattern": "a/b.go"}), action{read: true, target: "a/b.go"}, true},
		{toolCall("Bash", map[string]any{"command": "git grep -n validate -- '*.go'"}), action{pattern: "validate"}, true},
		{toolCall("Bash", map[string]any{"command": "timeout 5 rg -l Run"}), action{pattern: "Run"}, true},
		{toolCall("Bash", map[string]any{"command": "head -50 a/b.go"}), action{read: true, target: "a/b.go"}, true},
		// The file, not a sed script or an option's value.
		{toolCall("Bash", map[string]any{"command": "sed -n '10,40p' a/b.go"}), action{read: true, target: "a/b.go"}, true},
		{toolCall("Bash", map[string]any{"command": "head -n 50 /repo/a/b.go | grep func"}), action{read: true, target: "a/b.go"}, true},
		{toolCall("Bash", map[string]any{"command": "wc -l a/b.go"}), action{read: true, target: "a/b.go"}, true},
		{toolCall("Bash", map[string]any{"command": "awk 'NR>=5 && NR<=9' a/b.go"}), action{read: true, target: "a/b.go"}, true},
		// Nothing known: the first operand inside the repository.
		{toolCall("Bash", map[string]any{"command": "cat x/y.go z.go"}), action{read: true, target: "x/y.go"}, true},
		{toolCall("Bash", map[string]any{"command": "sed -i s/a/b/ a/b.go"}), action{}, false},
		{toolCall("Bash", map[string]any{"command": "go test ./..."}), action{}, false},
		{toolCall("Edit", map[string]any{"file_path": "/repo/a/b.go"}), action{}, false},
	} {
		got, ok := classify(c.in, "/repo", func(rel string) bool { return rel == "a/b.go" })
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("%s %s: %+v %v, want %+v %v", c.in.ToolName, c.in.ToolInput, got, ok, c.want, c.ok)
		}
	}
}

func newTestGuard(t *testing.T) (Guard, GuardOptions) {
	t.Helper()
	g := Guard{Dir: filepath.Join(t.TempDir(), "guard")}
	if err := g.SaveStatus(GraphStatus{Ref: "main", Commit: strings.Repeat("a", 40), Files: []string{"a/b.go"}}); err != nil {
		t.Fatal(err)
	}
	return g, GuardOptions{Root: "/repo", Head: Head{Ref: "main", Commit: strings.Repeat("a", 40)}, Now: time.Now()}
}

func hookOut(t *testing.T, out string) (ctx, deny string) {
	t.Helper()
	if out == "" {
		return "", ""
	}
	var v struct {
		H struct {
			Event   string `json:"hookEventName"`
			Context string `json:"additionalContext"`
			Perm    string `json:"permissionDecision"`
			Reason  string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatalf("hook output %q: %v", out, err)
	}
	if v.H.Perm == "deny" {
		return "", v.H.Reason
	}
	return v.H.Context, ""
}

func TestGuardNudgesWithinBudget(t *testing.T) {
	g, o := newTestGuard(t)
	read := toolCall("Read", map[string]any{"file_path": "/repo/a/b.go"})
	ctx, _ := hookOut(t, g.Decide(read, o))
	if !strings.Contains(ctx, `get_graph_node {"key":"a/b.go"}`) || strings.Contains(ctx, "moved") {
		t.Fatalf("read nudge: %q", ctx)
	}
	// Markdown reads point at doc_section.
	if err := g.SaveStatus(GraphStatus{Ref: "main", Commit: strings.Repeat("a", 40), Files: []string{"a/b.go", "docs/x.md"}}); err != nil {
		t.Fatal(err)
	}
	if ctx, _ := hookOut(t, g.Decide(toolCall("Read", map[string]any{"file_path": "/repo/docs/x.md"}), o)); !strings.Contains(ctx, "doc_section") {
		t.Fatalf("markdown nudge: %q", ctx)
	}
	// Files the graph does not hold, and other sessions' budgets.
	if out := g.Decide(toolCall("Read", map[string]any{"file_path": "/repo/README"}), o); out != "" {
		t.Errorf("file outside the graph: %s", out)
	}
	grep := toolCall("Grep", map[string]any{"pattern": "Ingest"})
	if ctx, _ := hookOut(t, g.Decide(grep, o)); !strings.Contains(ctx, `find_graph_nodes {"q":"Ingest"}`) {
		t.Fatalf("search nudge: %q", ctx)
	}
	n := 3
	for range 10 {
		if g.Decide(grep, o) != "" {
			n++
		}
	}
	if n != GuardNudgeCap {
		t.Errorf("%d nudges, want the cap of %d", n, GuardNudgeCap)
	}
	other := grep
	other.SessionID = "s2"
	if g.Decide(other, o) == "" {
		t.Error("another session shares the budget")
	}
	// Using a graph tool pauses nudges for the session.
	other.SessionID = "s3"
	if err := g.MarkQueried("s3"); err != nil {
		t.Fatal(err)
	}
	if out := g.Decide(other, o); out != "" {
		t.Errorf("nudged right after a graph query: %s", out)
	}
	if out := g.Decide(other, GuardOptions{Root: o.Root, Head: o.Head, Now: o.Now.Add(GuardQueryFresh + time.Minute)}); out == "" {
		t.Error("no nudge once the graph query is stale")
	}
}

func TestGuardStrictDeniesOnce(t *testing.T) {
	g, o := newTestGuard(t)
	o.Strict = true
	read := toolCall("Read", map[string]any{"file_path": "/repo/a/b.go"})
	if _, deny := hookOut(t, g.Decide(read, o)); !strings.Contains(deny, "get_graph_node") {
		t.Fatalf("first read not denied")
	}
	if ctx, deny := hookOut(t, g.Decide(read, o)); deny != "" || ctx == "" {
		t.Fatalf("second read: %q %q", ctx, deny)
	}
	// Bash is not denied without knowing the working copy matches HEAD,
	// and a stale graph only nudges.
	g2, o2 := newTestGuard(t)
	o2.Strict = true
	if _, deny := hookOut(t, g2.Decide(toolCall("Bash", map[string]any{"command": "cat a/b.go"}), o2)); deny != "" {
		t.Error("bash denied")
	}
	o2.Head.Commit = strings.Repeat("b", 40)
	ctx, deny := hookOut(t, g2.Decide(read, o2))
	if deny != "" || !strings.Contains(ctx, "HEAD has moved") {
		t.Errorf("stale graph: %q %q", ctx, deny)
	}
}

func TestGuardStrictRefusesShellReads(t *testing.T) {
	g, o := newTestGuard(t)
	o.Strict = true
	clean := true
	o.Unchanged = func(rel string) bool { return rel == "a/b.go" && clean }
	sed := toolCall("Bash", map[string]any{"command": "sed -n '10,40p' a/b.go"})
	// Every time, even right after a graph query: unlike Read, a shell read
	// of a committed file has nothing the graph cannot give.
	if err := g.MarkQueried("s1"); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if _, deny := hookOut(t, g.Decide(sed, o)); !strings.Contains(deny, `get_graph_source {"key":"a/b.go"}`) ||
			!strings.Contains(deny, "Read tool") {
			t.Fatalf("shell read %d not refused: %q", i, deny)
		}
	}
	for _, cmd := range []string{"wc -l a/b.go", "awk 'NR<5' a/b.go", "cat /repo/a/b.go | head"} {
		if _, deny := hookOut(t, g.Decide(toolCall("Bash", map[string]any{"command": cmd}), o)); deny == "" {
			t.Errorf("%s not refused", cmd)
		}
	}
	// The Read tool is still only asked about once.
	if err := os.Remove(filepath.Join(g.Dir, sessionKey("s1", "")+".queried")); err != nil {
		t.Fatal(err)
	}
	read := toolCall("Read", map[string]any{"file_path": "/repo/a/b.go"})
	g.Decide(read, o)
	if _, deny := hookOut(t, g.Decide(read, o)); deny != "" {
		t.Error("Read denied twice")
	}
	// Edited files, files outside the graph, non-strict mode and a stale
	// graph all let the shell read through.
	clean = false
	if _, deny := hookOut(t, g.Decide(sed, o)); deny != "" {
		t.Error("edited file refused")
	}
	clean = true
	if out := g.Decide(toolCall("Bash", map[string]any{"command": "cat README"}), o); out != "" {
		t.Errorf("file outside the graph: %s", out)
	}
	lax := o
	lax.Strict = false
	if _, deny := hookOut(t, g.Decide(sed, lax)); deny != "" {
		t.Error("refused without --strict")
	}
	stale := o
	stale.Head.Commit = strings.Repeat("b", 40)
	if _, deny := hookOut(t, g.Decide(sed, stale)); deny != "" {
		t.Error("refused while the graph lags HEAD")
	}
}

func TestRepoUnchanged(t *testing.T) {
	dir := t.TempDir()
	r, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a/b.go", "package a\n")
	write("a/c.go", "package a\n")
	wt, err := r.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err := wt.AddGlob("a"); err != nil {
		t.Fatal(err)
	}
	sig := &object.Signature{Name: "t", Email: "t@example.com", When: time.Now()}
	if _, err := wt.Commit("init", &git.CommitOptions{Author: sig}); err != nil {
		t.Fatal(err)
	}
	write("a/c.go", "package a // edited\n")
	write("a/new.go", "package a\n")
	repo, err := OpenRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	for rel, want := range map[string]bool{
		"a/b.go":   true,
		"a/c.go":   false, // edited
		"a/new.go": false, // not committed
		"a/gone":   false,
		"../x.go":  false,
	} {
		if got := repo.Unchanged(rel); got != want {
			t.Errorf("Unchanged(%q) = %v, want %v", rel, got, want)
		}
	}
	if err := os.Remove(filepath.Join(dir, "a", "b.go")); err != nil {
		t.Fatal(err)
	}
	if repo.Unchanged("a/b.go") {
		t.Error("a deleted file counts as unchanged")
	}
}

func TestUserSettingsPath(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "/cfg")
	if p, err := UserSettingsPath(); err != nil || p != filepath.Join("/cfg", "settings.json") {
		t.Errorf("with CLAUDE_CONFIG_DIR: %q %v", p, err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", "/home/u")
	if p, err := UserSettingsPath(); err != nil || p != filepath.Join("/home/u", ".claude", "settings.json") {
		t.Errorf("default: %q %v", p, err)
	}
}

func TestGuardSilentWithoutGraphOrSession(t *testing.T) {
	g := Guard{Dir: t.TempDir()}
	o := GuardOptions{Root: "/repo"}
	if out := g.Decide(toolCall("Grep", map[string]any{"pattern": "x"}), o); out != "" {
		t.Errorf("no graph: %s", out)
	}
	g, o = newTestGuard(t)
	in := toolCall("Grep", map[string]any{"pattern": "x"})
	in.SessionID = ""
	if out := g.Decide(in, o); out != "" {
		t.Errorf("no session: %s", out)
	}
}

func TestGuardCompactResetsBudget(t *testing.T) {
	g, o := newTestGuard(t)
	grep := toolCall("Grep", map[string]any{"pattern": "x"})
	for range GuardNudgeCap {
		g.Decide(grep, o)
	}
	if g.Decide(grep, o) != "" {
		t.Fatal("budget not spent")
	}
	start := GuardInput{SessionID: "s1", HookEventName: "SessionStart", Source: "compact", Cwd: "/repo"}
	if ctx, _ := hookOut(t, g.Decide(start, o)); !strings.Contains(ctx, "query_graph") {
		t.Fatalf("compact reminder: %q", ctx)
	}
	if g.Decide(grep, o) == "" {
		t.Error("budget not reset after compaction")
	}
	start.Source = "startup"
	if out := g.Decide(start, o); out != "" {
		t.Errorf("startup: %s", out)
	}
}

func TestMergeHooks(t *testing.T) {
	existing := []byte(`{
  "model": "opus",
  "hooks": {
    "PreToolUse": [
      {"matcher": "Bash", "hooks": [{"type": "command", "command": "lint-guard"}]},
      {"matcher": "Read", "hooks": [{"type": "command", "command": "/old/codeboard client hook-guard --strict"}]}
    ],
    "UserPromptSubmit": [{"hooks": [{"type": "command", "command": "codeboard client hook"}]}]
  }
}`)
	h := HookSettings{Command: "/usr/bin/codeboard"}
	once, err := MergeHooks(existing, h)
	if err != nil {
		t.Fatal(err)
	}
	twice, err := MergeHooks(once, h)
	if err != nil || string(once) != string(twice) {
		t.Fatalf("not idempotent:\n%s\n%s", once, twice)
	}
	s := string(once)
	for _, want := range []string{`"model": "opus"`, `"lint-guard"`, `"/usr/bin/codeboard client hook-guard"`, `"matcher": "compact"`} {
		if !strings.Contains(s, want) {
			t.Errorf("merged settings lack %s:\n%s", want, s)
		}
	}
	if strings.Contains(s, "/old/codeboard") || strings.Contains(s, "UserPromptSubmit") {
		t.Errorf("old Codeboard hooks kept:\n%s", s)
	}
	// An earlier client's signals hook goes: Hagane has no signals.
	old := []byte(`{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"codeboard client hook"}]}]}}`)
	if s, _ := MergeHooks(old, h); strings.Contains(string(s), "UserPromptSubmit") {
		t.Errorf("the signals hook was kept:\n%s", s)
	}
	strict, _ := MergeHooks(once, HookSettings{Command: "codeboard", Strict: true})
	if s := string(strict); !strings.Contains(s, "codeboard client hook-guard --strict") {
		t.Errorf("strict:\n%s", s)
	}
	if _, err := MergeHooks([]byte(`[1]`), h); err == nil {
		t.Error("accepted a non-object settings file")
	}
	// The shim form replaces the binary form and is itself replaced, either
	// way round, so each tool call runs one guard.
	viaShim, _ := MergeHooks(strict, HookSettings{Command: "/usr/bin/codeboard", Shim: "'/opt/my tools/codeboard-shim'", Strict: true})
	if s := string(viaShim); !strings.Contains(s, `"'/opt/my tools/codeboard-shim' hook-guard --strict"`) ||
		strings.Contains(s, "client hook-guard") || strings.Count(s, "hook-guard") != 2 {
		t.Errorf("shim hooks:\n%s", s)
	}
	back, _ := MergeHooks(viaShim, h)
	if s := string(back); strings.Contains(s, "codeboard-shim") || strings.Count(s, "hook-guard") != 2 {
		t.Errorf("binary hooks after the shim's:\n%s", s)
	}
}

func TestInstallHooks(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".claude", "settings.local.json")
	h := HookSettings{Command: "codeboard"}
	if changed, err := InstallHooks(path, h); err != nil || !changed {
		t.Fatalf("first install: %v %v", changed, err)
	}
	if changed, err := InstallHooks(path, h); err != nil || changed {
		t.Fatalf("second install changed the file: %v %v", changed, err)
	}
	if _, err := ReadSettings(path + ".bak"); err != nil {
		t.Fatal(err)
	}
	h.Strict = true
	if changed, err := InstallHooks(path, h); err != nil || !changed {
		t.Fatalf("strict install: %v %v", changed, err)
	}
	bak, err := ReadSettings(path + ".bak")
	if err != nil || strings.Contains(string(bak), "--strict") || !strings.Contains(string(bak), "hook-guard") {
		t.Fatalf("backup should hold the previous version: %s %v", bak, err)
	}
	if b, err := ReadSettings(filepath.Join(t.TempDir(), "missing", "settings.json")); err != nil || b != nil {
		t.Fatalf("missing settings: %q %v", b, err)
	}
}
