package hags_test

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/hags"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
)

// seeded is a runner against a new seeded Hagane, with token, in
// acme/widgets.
func seeded(t *testing.T, token string) (*runner, string) {
	t.Helper()
	s := servertest.New(t)
	ts := httptest.NewServer(server.New(s.Server))
	t.Cleanup(ts.Close)
	return &runner{t: t, dir: t.TempDir(), set: map[string]string{},
		env: map[string]string{"HAGANE_URL": ts.URL, "HAGANE_TOKEN": token, "HAGANE_REPO": "acme/widgets"}}, ts.URL
}

// TestProjects: an org's projects listed, an issue and a draft added to
// one, and its board shown by Status, as alice, acme's owner.
func TestProjects(t *testing.T) {
	t.Parallel()
	r, base := seeded(t, fixture.TokenAlice)
	if _, errs, code := r.run("", "project", "list"); code != 0 || !strings.Contains(errs, "No projects.") {
		t.Fatalf("no projects: %d %q", code, errs)
	}
	r.ok("", "api", "-X", "POST", "/orgs/acme/projects", "-f", "title=Roadmap", "-f", "short_description=What's next.")
	if out := r.ok("", "project", "list"); !strings.Contains(out, "1") || !strings.Contains(out, "Roadmap") {
		t.Errorf("project list: %q", out)
	}
	n := lastNumber(t, r.ok("", "issue", "create", "--title", "On the board"))
	if out := r.ok("", "project", "item-add", "1", "--issue", n, "--field", "Status=In progress"); !strings.Contains(out, "Added acme/widgets#"+n) ||
		!strings.Contains(out, base+"/acme/-/projects/1") {
		t.Errorf("item-add: %q", out)
	}
	r.ok("A draft's body.", "project", "item-add", "1", "--owner", "acme", "--title", "A draft", "--body", "-")
	if _, errs, code := r.run("", "project", "item-add", "1"); code != 1 || !strings.Contains(errs, "--issue") {
		t.Errorf("item-add with nothing: %d %q", code, errs)
	}
	out := r.ok("", "project", "view", "1") // the project's workflow puts the draft in Todo
	todo, doing := strings.Index(out, "Todo (1)"), strings.Index(out, "In progress (1)")
	if !strings.Contains(out, "Roadmap (acme #1)") || !strings.Contains(out, "What's next.") || todo < 0 || doing < todo ||
		!strings.Contains(out[todo:doing], "A draft") || !strings.Contains(out[doing:], "On the board") {
		t.Errorf("project view: %q", out)
	}
	var got struct {
		Project map[string]any   `json:"project"`
		Items   []map[string]any `json:"items"`
	}
	if err := json.Unmarshal([]byte(r.ok("", "project", "view", "1", "--json")), &got); err != nil || len(got.Items) != 2 || got.Project["title"] != "Roadmap" {
		t.Errorf("project view --json: %+v %v", got, err)
	}
	if _, _, code := r.run("", "project", "view", "9"); code != 1 {
		t.Errorf("a missing project: %d", code)
	}
	// A user's projects, when the owner isn't an org.
	r.ok("", "api", "-X", "POST", "/user/projects", "-f", "title=Alice's own")
	if out := r.ok("", "project", "list", "--owner", "alice"); !strings.Contains(out, "Alice's own") {
		t.Errorf("a user's projects: %q", out)
	}
}

// TestChat: an issue's thread and an org's channel, sent to and read.
func TestChat(t *testing.T) {
	t.Parallel()
	r, _ := seeded(t, fixture.TokenAlice)
	n := lastNumber(t, r.ok("", "issue", "create", "--title", "Talk about it"))
	if _, errs, code := r.run("", "chat", "read", n); code != 0 || !strings.Contains(errs, "No messages.") {
		t.Fatalf("an empty thread: %d %q", code, errs)
	}
	if out := r.ok("", "chat", "send", n, "--body", "First."); !strings.Contains(out, "Sent") {
		t.Errorf("chat send: %q", out)
	}
	r.ok("Second, from stdin.", "chat", "send", n, "--body-file", "-")
	out := r.ok("", "chat", "read", n)
	if first, second := strings.Index(out, "First."), strings.Index(out, "Second, from stdin."); first < 0 || second < first || !strings.Contains(out, "— alice, ") {
		t.Errorf("chat read: %q", out)
	}
	var msgs []map[string]any
	if err := json.Unmarshal([]byte(r.ok("", "chat", "read", n, "--limit", "1", "--json")), &msgs); err != nil || len(msgs) != 1 || msgs[0]["body"] != "Second, from stdin." {
		t.Errorf("chat read --json: %v %v", msgs, err)
	}

	r.ok("", "api", "-X", "POST", "/orgs/acme/channels", "-f", "name=general")
	r.ok("", "chat", "send", "--channel", "#general", "--body", "Hello, channel.")
	if out := r.ok("", "chat", "read", "--channel", "general", "--org", "acme"); !strings.Contains(out, "Hello, channel.") {
		t.Errorf("a channel: %q", out)
	}
	if out := r.ok("", "chat", "list"); !strings.Contains(out, "acme #general") {
		t.Errorf("chat list: %q", out)
	}
	if _, errs, code := r.run("", "chat", "read", "--channel", "nope"); code != 1 || !strings.Contains(errs, "no channel #nope") {
		t.Errorf("a missing channel: %d %q", code, errs)
	}
	if _, errs, code := r.run("", "chat", "send", n); code != 1 || !strings.Contains(errs, "--body") {
		t.Errorf("send with no body: %d %q", code, errs)
	}
}

// TestWiki: pages written from stdin and a file, listed and read, as
// bob, who writes acme/widgets.
func TestWiki(t *testing.T) {
	t.Parallel()
	r, base := seeded(t, fixture.TokenBob)
	if _, errs, code := r.run("", "wiki", "list"); code != 0 || !strings.Contains(errs, "No pages.") {
		t.Fatalf("an empty wiki: %d %q", code, errs)
	}
	if out := r.ok("# Welcome\n\nFrom stdin.\n", "wiki", "edit", "Home", "--file", "-"); strings.TrimSpace(out) != base+"/acme/widgets/wiki/Home" {
		t.Errorf("wiki edit: %q", out)
	}
	if err := os.WriteFile(filepath.Join(r.dir, "setup.md"), []byte("Steps.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.ok("", "wiki", "edit", "guides/Set-up.md", "--file", "setup.md", "--message", "Set-up, by hags")
	if out := r.ok("", "wiki", "list"); !strings.Contains(out, "Home") || !strings.Contains(out, "guides/Set-up") {
		t.Errorf("wiki list: %q", out)
	}
	if out := r.ok("", "wiki", "view", "guides/Set-up"); !strings.Contains(out, "Set up") || !strings.Contains(out, "Steps.") {
		t.Errorf("wiki view: %q", out)
	}
	var p map[string]any
	if err := json.Unmarshal([]byte(r.ok("", "wiki", "view", "Home", "--json")), &p); err != nil || p["body"] != "# Welcome\n\nFrom stdin.\n" {
		t.Errorf("wiki view --json: %v %v", p, err)
	}
	if _, _, code := r.run("", "wiki", "view", "Nope"); code != 1 {
		t.Errorf("a missing page: %d", code)
	}
	if _, errs, code := r.run("", "wiki", "edit", "Home"); code != 1 || !strings.Contains(errs, "--file") {
		t.Errorf("edit with no file: %d %q", code, errs)
	}
}

// TestCompletion: every command of the table is in Usage and in each
// shell's script, with its flags; the scripts parse, and bash's completes.
func TestCompletion(t *testing.T) {
	t.Parallel()
	r := &runner{t: t, dir: t.TempDir(), set: map[string]string{}, env: map[string]string{}}
	scripts := map[string]string{}
	for _, sh := range []string{"bash", "zsh", "fish"} {
		scripts[sh] = r.ok("", "completion", sh)
	}
	for _, k := range hags.Commands() {
		line := ""
		for l := range strings.SplitSeq(hags.Usage, "\n") {
			if f := strings.Fields(l); len(f) > 0 && f[0] == k.Group {
				line = l
			}
		}
		if line == "" || k.Sub != "" && !strings.Contains("|"+strings.TrimRight(strings.Fields(line)[1], ":")+"|", "|"+k.Sub+"|") {
			t.Errorf("Usage lacks %s %s", k.Group, k.Sub)
		}
		for sh, s := range scripts {
			if !strings.Contains(s, k.Group) || !strings.Contains(s, k.Sub) {
				t.Errorf("%s's script lacks %s %s", sh, k.Group, k.Sub)
			}
			for _, f := range k.Flags {
				want := f
				if sh == "fish" { // -l name, -s X
					want = "-s " + f[1:]
					if name, ok := strings.CutPrefix(f, "--"); ok {
						want = "-l " + name
					}
				}
				if !strings.Contains(s, want) {
					t.Errorf("%s's script lacks %s %s's %s", sh, k.Group, k.Sub, want)
				}
			}
		}
	}
	if len(hags.Commands()) < 40 {
		t.Errorf("only %d commands", len(hags.Commands()))
	}
	dir := t.TempDir()
	for sh, s := range scripts {
		if _, err := exec.LookPath(sh); err != nil {
			continue
		}
		p := filepath.Join(dir, sh)
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(sh, "-n", p).CombinedOutput(); err != nil { //nolint:gosec // G204: the test's own shells
			t.Errorf("%s -n: %v %s", sh, err, out)
		}
	}
	if _, err := exec.LookPath("bash"); err == nil {
		comp := func(cword string, words ...string) string {
			t.Helper()
			script := `source "$1"; shift; COMP_CWORD=$1; shift; COMP_WORDS=("$@"); _hags; echo "${COMPREPLY[*]}"`
			out, err := exec.Command("bash", append([]string{"-c", script, "x", filepath.Join(dir, "bash"), cword}, words...)...).CombinedOutput() //nolint:gosec // G204: the test's own script
			if err != nil {
				t.Fatalf("bash: %v %s", err, out)
			}
			return strings.TrimSpace(string(out))
		}
		if got := comp("1", "hags", "wi"); got != "wiki" {
			t.Errorf("hags wi: %q", got)
		}
		if got := comp("2", "hags", "project", "i"); got != "item-add" {
			t.Errorf("hags project i: %q", got)
		}
		if got := comp("3", "hags", "wiki", "edit", "--f"); got != "--file" {
			t.Errorf("hags wiki edit --f: %q", got)
		}
		if got := comp("2", "hags", "api", "--i"); got != "--input" {
			t.Errorf("hags api --i: %q", got)
		}
	}
}
