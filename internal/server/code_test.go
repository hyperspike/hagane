package server_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// val is *p, or the zero value.
func val[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

// Spike 3: the code pages through the generated client, every response
// checked against the spec. Reads by branch revalidate from the generation;
// reads by commit id are immutable.
func TestCodePages(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob := h.as(fixture.TokenBob)

	// The repo home: the root with last commits, the README and the count.
	home, err := bob.GetTreeWithResponse(ctx, "acme", "widgets", &client.GetTreeParams{CountCommits: ptr(true)})
	if err != nil {
		t.Fatal(err)
	}
	if home.StatusCode() != 200 {
		t.Fatalf("getTree: %d %s", home.StatusCode(), home.Body)
	}
	v := home.JSON200
	var names []string
	for _, e := range v.Entries {
		names = append(names, string(e.Type)+":"+e.Name)
	}
	if strings.Join(names, ",") != "tree:cmd,tree:docs,blob:README.md,blob:logo.png" || val(v.CommitCount) != 2 ||
		!strings.HasPrefix(val(v.Readme).Content, "# widgets") || len(v.Commits) != 2 || v.CommitId != h.srv.Git.Tip(fixture.RepoWidgets, "main") {
		t.Fatalf("home = %+v", v)
	}
	etag := home.HTTPResponse.Header.Get("ETag")
	if !strings.HasPrefix(etag, `"g7.`) || home.HTTPResponse.Header.Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("home ETag %q, Cache-Control %q", etag, home.HTTPResponse.Header.Get("Cache-Control"))
	}
	// Revalidation: 304 until a push moves the generation.
	again, _ := bob.GetTreeWithResponse(ctx, "acme", "widgets", &client.GetTreeParams{CountCommits: ptr(true), IfNoneMatch: &etag})
	if again.StatusCode() != http.StatusNotModified {
		t.Fatalf("revalidate: %d", again.StatusCode())
	}
	h.srv.Git.Push(fixture.RepoWidgets, "main", "Add a changelog", map[string]string{"CHANGELOG.md": "- widgets\n"})
	again, _ = bob.GetTreeWithResponse(ctx, "acme", "widgets", &client.GetTreeParams{CountCommits: ptr(true), IfNoneMatch: &etag})
	if again.StatusCode() != 200 || val(again.JSON200.CommitCount) != 3 || again.HTTPResponse.Header.Get("ETag") == etag {
		t.Fatalf("after a push: %d %s", again.StatusCode(), again.Body)
	}

	// Pages: a cursor pins nothing by itself; the SPA pages by commit id.
	main := again.JSON200.CommitId
	p1, _ := bob.GetTreeWithResponse(ctx, "acme", "widgets", &client.GetTreeParams{Ref: &main, Limit: ptr(2)})
	if p1.StatusCode() != 200 || len(p1.JSON200.Entries) != 2 || val(p1.JSON200.NextCursor) == "" || p1.JSON200.TotalEntries != 5 ||
		!strings.Contains(p1.HTTPResponse.Header.Get("Cache-Control"), "immutable") {
		t.Fatalf("page 1: %d %s", p1.StatusCode(), p1.Body)
	}
	p2, _ := bob.GetTreeWithResponse(ctx, "acme", "widgets", &client.GetTreeParams{Ref: &main, Limit: ptr(2), Cursor: p1.JSON200.NextCursor})
	if p2.StatusCode() != 200 || p2.JSON200.Entries[0].Name != "CHANGELOG.md" {
		t.Fatalf("page 2: %d %s", p2.StatusCode(), p2.Body)
	}
	// An immutable read revalidates with no gitdb call at all.
	imm := p1.HTTPResponse.Header.Get("ETag")
	if r, _ := bob.GetTreeWithResponse(ctx, "acme", "widgets", &client.GetTreeParams{Ref: &main, Limit: ptr(2), IfNoneMatch: &imm}); r.StatusCode() != 304 {
		t.Fatalf("immutable revalidate: %d", r.StatusCode())
	}

	// A subdirectory and a file.
	sub, _ := bob.GetTreeWithResponse(ctx, "acme", "widgets", &client.GetTreeParams{Path: ptr("cmd/widgets")})
	if sub.StatusCode() != 200 || len(sub.JSON200.Entries) != 1 || sub.JSON200.Entries[0].Path != "cmd/widgets/main.go" {
		t.Fatalf("subdir: %d %s", sub.StatusCode(), sub.Body)
	}
	blob, _ := bob.GetBlobWithResponse(ctx, "acme", "widgets", &client.GetBlobParams{Path: "cmd/widgets/main.go"})
	if blob.StatusCode() != 200 || val(blob.JSON200.Language) != "Go" || blob.JSON200.Lines != 5 || val(blob.JSON200.LastCommit).Subject != "Print a widget" {
		t.Fatalf("getBlob: %d %s", blob.StatusCode(), blob.Body)
	}
	bin, _ := bob.GetBlobWithResponse(ctx, "acme", "widgets", &client.GetBlobParams{Path: "logo.png"})
	if bin.StatusCode() != 200 || !bin.JSON200.File.Binary || string(bin.JSON200.File.Encoding) != "base64" || bin.JSON200.Lines != 0 {
		t.Fatalf("binary: %d %s", bin.StatusCode(), bin.Body)
	}
	raw, _ := bob.GetRawBlobWithResponse(ctx, "acme", "widgets", &client.GetRawBlobParams{Path: "logo.png"})
	if raw.StatusCode() != 200 || string(raw.Body) != "\x89PNG\x00\x01" || raw.HTTPResponse.Header.Get("Content-Disposition") != "attachment" ||
		!strings.Contains(raw.HTTPResponse.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("getRawBlob: %d %q %v", raw.StatusCode(), raw.Body, raw.HTTPResponse.Header)
	}

	// A commit, immutable.
	cm, _ := bob.GetCommitWithResponse(ctx, "acme", "widgets", main, nil)
	if cm.StatusCode() != 200 || len(cm.JSON200.Files) != 1 || string(cm.JSON200.Files[0].Status) != "added" || val(cm.JSON200.Commit.Body) == "" ||
		!strings.Contains(cm.HTTPResponse.Header.Get("Cache-Control"), "immutable") {
		t.Fatalf("getCommit: %d %s", cm.StatusCode(), cm.Body)
	}

	// A pull request's view of feature/x into main: three-dot, then patches by page.
	cmp, _ := bob.CompareCommitsWithResponse(ctx, "acme", "widgets", &client.CompareCommitsParams{Base: "main", Head: "feature/x", Mergeable: ptr(true)})
	if cmp.StatusCode() != 200 {
		t.Fatalf("compareCommits: %d %s", cmp.StatusCode(), cmp.Body)
	}
	c := cmp.JSON200
	if c.Ahead != 2 || c.Behind != 1 || len(c.Files) != 2 || val(c.DiffBaseId) != val(c.MergeBaseId) || !val(c.Mergeable).Mergeable {
		t.Fatalf("compare = %+v", c)
	}
	fp, _ := bob.ListCompareFilesWithResponse(ctx, "acme", "widgets", &client.ListCompareFilesParams{BaseId: val(c.DiffBaseId), HeadId: c.HeadId, Limit: ptr(1)})
	if fp.StatusCode() != 200 || len(fp.JSON200.Files) != 1 || val(fp.JSON200.Files[0].Patch) == "" || val(fp.JSON200.NextCursor) == "" {
		t.Fatalf("listCompareFiles: %d %s", fp.StatusCode(), fp.Body)
	}
	fp2, _ := bob.ListCompareFilesWithResponse(ctx, "acme", "widgets", &client.ListCompareFilesParams{BaseId: val(c.DiffBaseId), HeadId: c.HeadId, Limit: ptr(1), Cursor: fp.JSON200.NextCursor})
	if fp2.StatusCode() != 200 || len(fp2.JSON200.Files) != 1 || val(fp2.JSON200.NextCursor) != "" || fp2.JSON200.Files[0].Path == fp.JSON200.Files[0].Path {
		t.Fatalf("page 2: %d %s", fp2.StatusCode(), fp2.Body)
	}

	// Blame.
	bl, _ := bob.GetBlameWithResponse(ctx, "acme", "widgets", &client.GetBlameParams{Path: "cmd/widgets/main.go"})
	if bl.StatusCode() != 200 || len(bl.JSON200.Ranges) != 2 || len(bl.JSON200.Commits) != 2 || bl.JSON200.Ranges[0].Count != 2 {
		t.Fatalf("getBlame: %d %s", bl.StatusCode(), bl.Body)
	}

	// Agents read code like their human; visibility hides the repo from others.
	if r, _ := h.as(fixture.TokenAgentBob).GetTreeWithResponse(ctx, "acme", "widgets", nil); r.StatusCode() != 200 {
		t.Fatalf("agent: %d", r.StatusCode())
	}
	if r, _ := h.as(fixture.TokenCarol).GetTreeWithResponse(ctx, "acme", "widgets", nil); r.StatusCode() != 404 {
		t.Fatalf("carol: %d", r.StatusCode())
	}
	if r, _ := h.as("").GetTreeWithResponse(ctx, "acme", "site", nil); r.StatusCode() != 200 {
		t.Fatalf("anonymous on a public repo: %d %s", r.StatusCode(), r.Body)
	}
}

func TestCodePageErrors(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob := h.as(fixture.TokenBob)
	cases := []struct {
		name string
		do   func() (int, []byte)
		want int
		code string
	}{
		{"dot-dot", func() (int, []byte) {
			r, _ := bob.GetBlobWithResponse(ctx, "acme", "widgets", &client.GetBlobParams{Path: "cmd/../README.md"})
			return r.StatusCode(), r.Body
		}, 400, "invalid_path"},
		{"leading slash", func() (int, []byte) {
			r, _ := bob.GetBlobWithResponse(ctx, "acme", "widgets", &client.GetBlobParams{Path: "/README.md"})
			return r.StatusCode(), r.Body
		}, 400, "invalid_request"},
		{"tree of a file", func() (int, []byte) {
			r, _ := bob.GetTreeWithResponse(ctx, "acme", "widgets", &client.GetTreeParams{Path: ptr("README.md")})
			return r.StatusCode(), r.Body
		}, 400, "not_a_directory"},
		{"blob of a directory", func() (int, []byte) {
			r, _ := bob.GetBlobWithResponse(ctx, "acme", "widgets", &client.GetBlobParams{Path: "cmd"})
			return r.StatusCode(), r.Body
		}, 400, "not_a_file"},
		{"no such ref", func() (int, []byte) {
			r, _ := bob.GetTreeWithResponse(ctx, "acme", "widgets", &client.GetTreeParams{Ref: ptr("nope")})
			return r.StatusCode(), r.Body
		}, 404, "not_found"},
		{"short commit id", func() (int, []byte) {
			r, _ := bob.GetCommitWithResponse(ctx, "acme", "widgets", "abc123", nil)
			return r.StatusCode(), r.Body
		}, 400, "invalid_request"},
		{"blame range", func() (int, []byte) {
			r, _ := bob.GetBlameWithResponse(ctx, "acme", "widgets", &client.GetBlameParams{Path: "README.md", FromLine: ptr(10), ToLine: ptr(2)})
			return r.StatusCode(), r.Body
		}, 400, "invalid_range"},
		{"bad cursor", func() (int, []byte) {
			r, _ := bob.GetTreeWithResponse(ctx, "acme", "widgets", &client.GetTreeParams{Cursor: ptr("!!")})
			return r.StatusCode(), r.Body
		}, 400, "invalid_cursor"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, body := c.do()
			if c.code == "invalid_request" && (!strings.Contains(string(body), `"field":"`) || strings.Contains(string(body), `"field":""`)) {
				t.Fatalf("no field named: %s", body)
			}
			if got != c.want || code(t, body) != c.code {
				t.Fatalf("got %d %s, want %d %s", got, body, c.want, c.code)
			}
		})
	}
}

// The history page and the tag list.
func TestHistoryAndTags(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob := h.as(fixture.TokenBob)

	all, err := bob.ListCommitsWithResponse(ctx, "acme", "widgets", &client.ListCommitsParams{})
	if err != nil {
		t.Fatal(err)
	}
	if all.StatusCode() != 200 || len(all.JSON200.Items) != 2 || all.JSON200.Items[0].Subject != "Print a widget" ||
		all.JSON200.Items[0].Body != nil || all.JSON200.NextCursor != nil {
		t.Fatalf("listCommits: %d %s", all.StatusCode(), all.Body)
	}
	if !strings.HasPrefix(all.HTTPResponse.Header.Get("ETag"), `"g7.`) {
		t.Fatalf("ETag %q", all.HTTPResponse.Header.Get("ETag"))
	}
	// A branch, paged one at a time; a cursor walks on.
	p1, _ := bob.ListCommitsWithResponse(ctx, "acme", "widgets", &client.ListCommitsParams{Ref: ptr("feature/x"), Limit: ptr(1)})
	if p1.StatusCode() != 200 || len(p1.JSON200.Items) != 1 || p1.JSON200.Items[0].Subject != "Drop the guide" || p1.JSON200.NextCursor == nil {
		t.Fatalf("page 1: %d %s", p1.StatusCode(), p1.Body)
	}
	p2, _ := bob.ListCommitsWithResponse(ctx, "acme", "widgets", &client.ListCommitsParams{Ref: ptr("feature/x"), Limit: ptr(1), Cursor: p1.JSON200.NextCursor})
	if p2.StatusCode() != 200 || len(p2.JSON200.Items) != 1 || p2.JSON200.Items[0].Subject != "Add the w package" {
		t.Fatalf("page 2: %d %s", p2.StatusCode(), p2.Body)
	}
	// Only the commits that change a path; a commit id is immutable.
	tip := h.srv.Git.Tip(fixture.RepoWidgets, "feature/x")
	docs, _ := bob.ListCommitsWithResponse(ctx, "acme", "widgets", &client.ListCommitsParams{Ref: &tip, Path: ptr("docs")})
	var subjects []string
	for _, c := range docs.JSON200.Items {
		subjects = append(subjects, c.Subject)
	}
	if docs.StatusCode() != 200 || strings.Join(subjects, "|") != "Drop the guide|Print a widget" ||
		!strings.Contains(docs.HTTPResponse.Header.Get("Cache-Control"), "immutable") {
		t.Fatalf("path filter: %d %s", docs.StatusCode(), docs.Body)
	}
	if r, _ := bob.ListCommitsWithResponse(ctx, "acme", "widgets", &client.ListCommitsParams{Path: ptr("../x")}); r.StatusCode() != 400 {
		t.Fatalf("bad path: %d", r.StatusCode())
	}
	if r, _ := bob.ListCommitsWithResponse(ctx, "acme", "widgets", &client.ListCommitsParams{Ref: ptr("nope")}); r.StatusCode() != 404 {
		t.Fatalf("missing ref: %d", r.StatusCode())
	}

	// Tags, newest first by default, and a tag names a revision anywhere a ref does.
	h.srv.Git.Tag(fixture.RepoWidgets, "v1.0.0", h.srv.Git.Tip(fixture.RepoWidgets, "main"))
	tags, _ := bob.ListTagsWithResponse(ctx, "acme", "widgets", &client.ListTagsParams{})
	if tags.StatusCode() != 200 || len(tags.JSON200.Items) != 2 || tags.JSON200.Items[0].Name != "v1.0.0" ||
		tags.JSON200.Items[0].Created == nil || !tags.JSON200.Items[0].Created.After(*tags.JSON200.Items[1].Created) {
		t.Fatalf("listTags: %d %s", tags.StatusCode(), tags.Body)
	}
	byName, _ := bob.ListTagsWithResponse(ctx, "acme", "widgets", &client.ListTagsParams{Sort: ptr(client.Name), Limit: ptr(1)})
	if byName.StatusCode() != 200 || len(byName.JSON200.Items) != 1 || byName.JSON200.Items[0].Name != "v0.1.0" || byName.JSON200.NextCursor == nil {
		t.Fatalf("listTags by name: %d %s", byName.StatusCode(), byName.Body)
	}
	if bad, _ := bob.ListTagsWithResponse(ctx, "acme", "widgets", &client.ListTagsParams{Sort: ptr(client.ListTagsParamsSort("size"))}); bad.StatusCode() != 400 {
		t.Fatalf("bad sort: %d", bad.StatusCode())
	}
	tags.JSON200.Items = tags.JSON200.Items[1:] // v0.1.0
	at, _ := bob.GetTreeWithResponse(ctx, "acme", "widgets", &client.GetTreeParams{Ref: ptr("v0.1.0")})
	if at.StatusCode() != 200 || at.JSON200.CommitId != tags.JSON200.Items[0].Target || at.JSON200.Commit.Subject != "First commit" {
		t.Fatalf("tree at tag: %d %s", at.StatusCode(), at.Body)
	}

	// Someone who can't see the repo can't see its history either.
	if r, _ := h.as(fixture.TokenCarol).ListCommitsWithResponse(ctx, "acme", "widgets", &client.ListCommitsParams{}); r.StatusCode() != 404 {
		t.Fatalf("carol: %d", r.StatusCode())
	}
}

func TestRenderedFile(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob := h.as(fixture.TokenBob)
	h.srv.Git.Push(fixture.RepoWidgets, "main", "Docs", map[string]string{
		"docs/use.md": "# Use it\n\nSee [the guide](guide.md), [top](#use-it) and ![logo](../logo.png).\n\n<script>alert(1)</script>\n"})

	r, err := bob.GetRenderedFileWithResponse(ctx, "acme", "widgets", &client.GetRenderedFileParams{Path: "docs/use.md"})
	if err != nil {
		t.Fatal(err)
	}
	if r.StatusCode() != 200 {
		t.Fatalf("render: %d %s", r.StatusCode(), r.Body)
	}
	html := r.JSON200.Html
	for _, want := range []string{`<h1 id="user-content-use-it">`, `href="/acme/widgets/blob/main/docs/guide.md"`,
		`href="#user-content-use-it"`, `src="/api/v1/repos/acme/widgets/raw?path=logo.png&amp;ref=main"`} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %s in %s", want, html)
		}
	}
	if strings.Contains(html, "<script") || r.JSON200.CommitId != h.srv.Git.Tip(fixture.RepoWidgets, "main") {
		t.Errorf("render: %+v", r.JSON200)
	}
	etag := r.HTTPResponse.Header.Get("ETag")
	if again, _ := bob.GetRenderedFileWithResponse(ctx, "acme", "widgets", &client.GetRenderedFileParams{Path: "docs/use.md", IfNoneMatch: &etag}); again.StatusCode() != 304 {
		t.Errorf("revalidate: %d", again.StatusCode())
	}
	// Only Markdown, and only for those who can read the repo.
	if r, _ := bob.GetRenderedFileWithResponse(ctx, "acme", "widgets", &client.GetRenderedFileParams{Path: "cmd/widgets/main.go"}); r.StatusCode() != 400 || code(t, r.Body) != "not_renderable" {
		t.Errorf("a Go file: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := h.as(fixture.TokenCarol).GetRenderedFileWithResponse(ctx, "acme", "widgets", &client.GetRenderedFileParams{Path: "README.md"}); r.StatusCode() != 404 {
		t.Errorf("carol: %d", r.StatusCode())
	}
}

func TestBlobHighlight(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob := h.as(fixture.TokenBob)
	r, err := bob.GetBlobWithResponse(ctx, "acme", "widgets", &client.GetBlobParams{Path: "cmd/widgets/main.go", Highlight: ptr(true)})
	if err != nil {
		t.Fatal(err)
	}
	hl := val(r.JSON200.Highlight)
	if r.StatusCode() != 200 || len(hl) != r.JSON200.Lines || hl[0][0][0] != "k" || hl[0][0][1] != "package" {
		t.Fatalf("highlight: %d %s", r.StatusCode(), r.Body)
	}
	// Without asking, and for files no lexer fits, there is none; the ETag tells the two reads apart.
	plain, _ := bob.GetBlobWithResponse(ctx, "acme", "widgets", &client.GetBlobParams{Path: "cmd/widgets/main.go"})
	if plain.JSON200.Highlight != nil || plain.HTTPResponse.Header.Get("ETag") == r.HTTPResponse.Header.Get("ETag") {
		t.Fatalf("plain: %s", plain.Body)
	}
	if png, _ := bob.GetBlobWithResponse(ctx, "acme", "widgets", &client.GetBlobParams{Path: "logo.png", Highlight: ptr(true)}); png.JSON200.Highlight != nil {
		t.Fatalf("binary: %s", png.Body)
	}
	// The runs were cached once, and a second read answers the same from
	// the cache.
	var keys []string
	for _, k := range h.srv.Results.Keys() {
		if strings.HasPrefix(k, "hagane:c:highlight:") {
			keys = append(keys, k)
		}
	}
	if len(keys) != 1 {
		t.Fatalf("highlight keys %q, want one", keys)
	}
	again, _ := bob.GetBlobWithResponse(ctx, "acme", "widgets", &client.GetBlobParams{Path: "cmd/widgets/main.go", Highlight: ptr(true)})
	if !reflect.DeepEqual(val(again.JSON200.Highlight), hl) {
		t.Fatalf("from the cache: %v, want %v", again.JSON200.Highlight, hl)
	}
}

func TestBlameAndDiffHighlight(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob := h.as(fixture.TokenBob)
	bl, err := bob.GetBlameWithResponse(ctx, "acme", "widgets", &client.GetBlameParams{Path: "cmd/widgets/main.go", Highlight: ptr(true)})
	if err != nil {
		t.Fatal(err)
	}
	if bl.StatusCode() != 200 {
		t.Fatalf("blame: %d %s", bl.StatusCode(), bl.Body)
	}
	for _, r := range bl.JSON200.Ranges {
		if hl := val(r.Highlight); len(hl) != len(r.Lines) {
			t.Fatalf("blame range %+v", r)
		}
	}
	if first := val(bl.JSON200.Ranges[0].Highlight); first[0][0][0] != "k" {
		t.Errorf("blame line 1: %v", first)
	}

	tip := h.srv.Git.Tip(fixture.RepoWidgets, "main")
	c, _ := bob.GetCommitWithResponse(ctx, "acme", "widgets", tip, &client.GetCommitParams{Highlight: ptr(true)})
	if c.StatusCode() != 200 {
		t.Fatalf("commit: %d %s", c.StatusCode(), c.Body)
	}
	for _, f := range c.JSON200.Files {
		hl := val(f.Highlight)
		lines := strings.Split(strings.TrimSuffix(val(f.Patch), "\n"), "\n")
		if strings.HasSuffix(f.Path, ".go") && len(hl) != len(lines) {
			t.Errorf("%s: %d runs for %d patch lines", f.Path, len(hl), len(lines))
		}
	}
	plain, _ := bob.GetCommitWithResponse(ctx, "acme", "widgets", tip, &client.GetCommitParams{})
	if plain.JSON200.Files[0].Highlight != nil || plain.HTTPResponse.Header.Get("ETag") == c.HTTPResponse.Header.Get("ETag") {
		t.Errorf("unasked: %s", plain.Body)
	}

	cmp, _ := bob.CompareCommitsWithResponse(ctx, "acme", "widgets", &client.CompareCommitsParams{Base: "main", Head: "feature/x"})
	files, _ := bob.ListCompareFilesWithResponse(ctx, "acme", "widgets", &client.ListCompareFilesParams{BaseId: val(cmp.JSON200.DiffBaseId),
		HeadId: cmp.JSON200.HeadId, Highlight: ptr(true)})
	if files.StatusCode() != 200 {
		t.Fatalf("compare files: %d %s", files.StatusCode(), files.Body)
	}
	for _, f := range files.JSON200.Files {
		if strings.HasSuffix(f.Path, ".go") && f.Highlight == nil {
			t.Errorf("%s has no runs", f.Path)
		}
	}
}
