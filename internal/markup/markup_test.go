package markup_test

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/markup"
)

var base = markup.Base{Owner: "acme", Repo: "widgets", Ref: "feature/x", Dir: "docs", Raw: "/api/ui/repos/acme/widgets/raw"}

func render(t *testing.T, src string) string {
	t.Helper()
	out, err := markup.Render([]byte(src), base)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRender(t *testing.T) {
	for _, c := range []struct{ name, src, want string }{
		{"heading id is prefixed", "# Get started", `<h1 id="user-content-get-started">Get started</h1>`},
		{"fragment link follows", "[x](#get-started)", `<a href="#user-content-get-started" rel="nofollow">x</a>`},
		{"relative file", "[g](guide.md)", `<a href="/acme/widgets/blob/feature%2Fx/docs/guide.md" rel="nofollow">g</a>`},
		{"parent, with fragment", "[r](../README.md#use)", `<a href="/acme/widgets/blob/feature%2Fx/README.md#user-content-use" rel="nofollow">r</a>`},
		{"rooted, a directory", "[p](/pkg/w/)", `<a href="/acme/widgets/tree/feature%2Fx/pkg/w" rel="nofollow">p</a>`},
		{"can't climb out", "[x](../../../etc/passwd)", `<a href="/acme/widgets/blob/feature%2Fx/etc/passwd" rel="nofollow">x</a>`},
		{"image from the repo", "![logo](../logo.png)", `<img src="/api/ui/repos/acme/widgets/raw?path=logo.png&amp;ref=feature%2Fx" alt="logo">`},
		{"external link", "[e](https://example.com/a)", `<a href="https://example.com/a" rel="nofollow noopener" target="_blank">e</a>`},
		{"table", "|a|\n|-|\n|1|", "<table>"},
		{"task list", "- [x] done", `<input checked="" disabled="" type="checkbox">`},
		{"code language", "```go\nx\n```", `<code class="language-go">`},
	} {
		if got := render(t, c.src); !strings.Contains(got, c.want) {
			t.Errorf("%s: got %s, want it to contain %s", c.name, got, c.want)
		}
	}
}

// Whatever a repository holds, nothing that runs gets through.
func TestRenderIsSafe(t *testing.T) {
	for _, src := range []string{
		`<script>alert(1)</script>`,
		`<img src=x onerror=alert(1)>`,
		`[x](javascript:alert(1))`,
		`[x](JaVaScRiPt:alert(1))`,
		`[x](data:text/html,<script>alert(1)</script>)`,
		`![x](javascript:alert(1))`,
		`<a href="javascript:alert(1)">x</a>`,
		`<iframe src="https://evil.test"></iframe>`,
		`<svg onload=alert(1)>`,
		`<style>body{display:none}</style>`,
		`<form action="https://evil.test"><input name=x></form>`,
		`<div style="position:fixed">x</div>`,
		`<h1 id="app">clobber</h1>`,
		"[x](<javascript:alert(1)>)",
		`<a href="//evil.test">x</a>`,
	} {
		got := strings.ToLower(render(t, src))
		for _, bad := range []string{"<script", "onerror", "onload", "javascript:", "data:text", "<iframe", "<svg", "<style", "<form", "style=", `id="app"`, "//evil"} {
			if strings.Contains(got, bad) {
				t.Errorf("%q rendered %q (has %s)", src, got, bad)
			}
		}
	}
}
