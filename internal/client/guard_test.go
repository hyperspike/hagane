package client

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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
		{toolCall("Bash", map[string]any{"command": "sed -i s/a/b/ a/b.go"}), action{}, false},
		{toolCall("Bash", map[string]any{"command": "go test ./..."}), action{}, false},
		{toolCall("Edit", map[string]any{"file_path": "/repo/a/b.go"}), action{}, false},
	} {
		got, ok := classify(c.in, "/repo")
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
	if !strings.Contains(ctx, `graph_node {"node":"a/b.go"}`) || strings.Contains(ctx, "moved") {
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
	if ctx, _ := hookOut(t, g.Decide(grep, o)); !strings.Contains(ctx, `graph_find {"query":"Ingest"}`) {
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
	if _, deny := hookOut(t, g.Decide(read, o)); !strings.Contains(deny, "graph_node") {
		t.Fatalf("first read not denied")
	}
	if ctx, deny := hookOut(t, g.Decide(read, o)); deny != "" || ctx == "" {
		t.Fatalf("second read: %q %q", ctx, deny)
	}
	// Bash is never denied, and a stale graph only nudges.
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
	if ctx, _ := hookOut(t, g.Decide(start, o)); !strings.Contains(ctx, "graph_query") {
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
	withSignals, _ := MergeHooks(once, HookSettings{Command: "codeboard", Strict: true, Signals: true})
	if s := string(withSignals); !strings.Contains(s, "codeboard client hook-guard --strict") || !strings.Contains(s, `"codeboard client hook"`) {
		t.Errorf("strict and signals:\n%s", s)
	}
	if _, err := MergeHooks([]byte(`[1]`), h); err == nil {
		t.Error("accepted a non-object settings file")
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
