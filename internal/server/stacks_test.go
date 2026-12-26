package server_test

import (
	"errors"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

// TestStackedPulls: pull requests stacked on one another (s1 on main, s2
// on s1, s3 on s2), each changing the same file in turn. The stack read
// from any of them; squashing the bottom one restacks those above (s2
// rebased onto main with only its own commit, s3 onto s2's new tip); a
// merge made by a push is restacked by the worker, as the pusher; a
// restack by hand; and merging a whole stack, stopping at one blocked.
func TestStackedPulls(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave)
	git := h.srv.Git
	W := fixture.RepoWidgets
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 42 WHERE id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.Pushes(ctx); err != nil { // the cursor, from here on
		t.Fatal(err)
	}
	branch := func(name, from string) {
		t.Helper()
		r, err := bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: name, From: from})
		want(t, "branch "+name, r, err, 201)
	}
	open := func(head, base string) client.Pull {
		t.Helper()
		r, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "From " + head, Head: head, Base: base})
		want(t, "open "+head, r, err, 201)
		return *r.JSON201
	}
	get := func(n int64) client.Pull {
		t.Helper()
		r, err := bob.GetPullWithResponse(ctx, "acme", "widgets", n)
		want(t, "get", r, err, 200)
		return *r.JSON200
	}
	stack := func(n int64) client.PullStack {
		t.Helper()
		r, err := bob.GetPullStackWithResponse(ctx, "acme", "widgets", n)
		want(t, "stack", r, err, 200)
		return *r.JSON200
	}
	files := func(base, head string) map[string]bool {
		t.Helper()
		cv, err := bob.CompareCommitsWithResponse(ctx, "acme", "widgets", &client.CompareCommitsParams{Base: base, Head: head})
		want(t, "compare", cv, err, 200)
		out := map[string]bool{}
		for _, f := range cv.JSON200.Files {
			out[f.Path] = true
		}
		return out
	}

	// s1 changes stack.txt twice; s2 changes it again and adds s2.txt;
	// s3 adds s3.txt.
	branch("s1", "main")
	git.Push(W, "s1", "s1: a", map[string]string{"stack.txt": "a\n"})
	git.Push(W, "s1", "s1: b", map[string]string{"stack.txt": "b\n"})
	branch("s2", "s1")
	git.Push(W, "s2", "s2", map[string]string{"stack.txt": "c\n", "s2.txt": "2\n"})
	branch("s3", "s2")
	git.Push(W, "s3", "s3", map[string]string{"s3.txt": "3\n"})
	p1, p2, p3 := open("s1", "main"), open("s2", "s1"), open("s3", "s2")
	if p2.Commits != 1 || p3.Commits != 1 {
		t.Fatalf("commits %d, %d", p2.Commits, p3.Commits)
	}

	// The stack, from the middle: bottom first, s2 current.
	st := stack(p2.Number)
	if st.Base != "main" || len(st.Pulls) != 3 {
		t.Fatalf("stack %+v", st)
	}
	for n, e := range st.Pulls {
		if e.Number != []int64{p1.Number, p2.Number, p3.Number}[n] || e.Depth != n || e.Current != (n == 1) || e.Restack != nil {
			t.Fatalf("entry %d: %+v", n, e)
		}
	}
	if st.Pulls[0].Below != nil || *st.Pulls[1].Below != p1.Number || *st.Pulls[2].Below != p2.Number {
		t.Fatalf("below %+v", st.Pulls)
	}
	ds, err := dave.GetPullStackWithResponse(ctx, "acme", "widgets", p2.Number)
	want(t, "dave can't see widgets", ds, err, 404)
	rs, err := bob.RestackPullWithResponse(ctx, "acme", "widgets", p2.Number)
	want(t, "restack before anything merged", rs, err, 409)
	if code(t, rs.Body) != "not_stacked" {
		t.Fatalf("problem %s", rs.Body)
	}
	ms, err := bob.MergePullStackWithResponse(ctx, "acme", "widgets", p1.Number, nil, client.MergePullStack{})
	want(t, "a stack of one", ms, err, 409)

	// Squash s1: s2 goes onto main with only its own commit (s1's,
	// replayed onto the squash, would conflict on stack.txt), and s3
	// follows s2's new head.
	old2, old3 := git.Tip(W, "s2"), git.Tip(W, "s3")
	squash := client.MergeMethodSquash
	m, err := bob.MergePullWithResponse(ctx, "acme", "widgets", p1.Number, nil, client.MergePull{Method: &squash, DeleteBranch: ptr(true)})
	want(t, "squash s1", m, err, 200)
	if a := h.srv.Last(t); a.Event != "pull.merged" {
		t.Fatalf("audit %+v", a) // the restack doesn't take the merge's record
	}
	g2, g3 := get(p2.Number), get(p3.Number)
	if g2.Base.Ref != "main" || g2.Head.Sha == old2 || g2.Commits != 1 || g2.Mergeable == nil || !*g2.Mergeable {
		t.Fatalf("s2 %+v", g2)
	}
	if f := files(git.Tip(W, "main"), git.Tip(W, "s2")); len(f) != 2 || !f["stack.txt"] || !f["s2.txt"] {
		t.Fatalf("s2 changes %v", f)
	}
	if g3.Base.Ref != "s2" || g3.Head.Sha == old3 || g3.Commits != 1 {
		t.Fatalf("s3 %+v", g3)
	}
	if f := files(git.Tip(W, "s2"), git.Tip(W, "s3")); len(f) != 1 || !f["s3.txt"] {
		t.Fatalf("s3 changes %v", f)
	}
	if git.Tip(W, "s1") != "" {
		t.Fatal("s1 wasn't deleted")
	}
	tl, err := bob.ListIssueTimelineWithResponse(ctx, "acme", "widgets", p2.Number, nil)
	want(t, "timeline", tl, err, 200)
	found := false
	for _, it := range tl.JSON200.Items {
		if it.Kind == client.TimelineRestacked && it.Data != nil {
			d := *it.Data
			found = d["base_from"] == "s1" && d["base_to"] == "main" && d["head_to"] == git.Tip(W, "s2")
		}
	}
	if !found {
		t.Fatalf("no restacked entry: %+v", tl.JSON200.Items)
	}
	if st := stack(p3.Number); st.Base != "main" || len(st.Pulls) != 2 || st.Pulls[0].Number != p2.Number {
		t.Fatalf("stack after %+v", st)
	}

	// Merged by a push (main fast-forwarded to s2): the worker restacks
	// s3 as the pusher, onto main by its base alone.
	git.MoveAs(W, "main", git.Tip(W, "s2"), 42)
	if err := h.srv.Pushes(ctx); err != nil {
		t.Fatal(err)
	}
	if g := get(p2.Number); !g.Merged {
		t.Fatalf("s2 not merged outside: %+v", g)
	}
	before3 := git.Tip(W, "s3")
	h.srv.Advance(time.Until(fixture.Now) * -1) // the push is stamped with the wall clock
	if n, err := h.srv.Restacks(ctx); err != nil || n != 1 {
		t.Fatalf("restacks %d, %v", n, err)
	}
	if g := get(p3.Number); g.Base.Ref != "main" || g.Head.Sha != before3 || g.Commits != 1 {
		t.Fatalf("s3 after the worker %+v", g)
	}
	if n, err := h.srv.Restacks(ctx); err != nil || n != 0 {
		t.Fatalf("restacks again %d, %v", n, err)
	}

	// By hand: s5 on s4; s4 merged by merge commit leaves s5 to restack,
	// its base alone, when the worker had no one to do it as.
	branch("s4", "main")
	git.Push(W, "s4", "s4", map[string]string{"s4.txt": "4\n"})
	branch("s5", "s4")
	git.Push(W, "s5", "s5", map[string]string{"s5.txt": "5\n"})
	p4, p5 := open("s4", "main"), open("s5", "s4")
	git.MoveAs(W, "main", git.Tip(W, "s4"), 0) // nobody Hagane knows
	if err := h.srv.Pushes(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := h.srv.Restacks(ctx); err != nil || n != 0 {
		t.Fatalf("restacks with no merger %d, %v", n, err)
	}
	if st := stack(p5.Number); len(st.Pulls) != 1 || st.Pulls[0].Restack == nil || *st.Pulls[0].Restack != p4.Number {
		t.Fatalf("restack offered %+v", st)
	}
	rs, err = h.as(fixture.TokenBobReadOnly).RestackPullWithResponse(ctx, "acme", "widgets", p5.Number)
	want(t, "a read-only token", rs, err, 403)
	rs, err = bob.RestackPullWithResponse(ctx, "acme", "widgets", p5.Number)
	want(t, "restack s5", rs, err, 200)
	if r := rs.JSON200; r.Merged != p4.Number || r.FromBase != "s4" || r.ToBase != "main" || r.Rebased || r.Pull.Base.Ref != "main" {
		t.Fatalf("restack %+v", r)
	}
	if a := h.srv.Last(t); a.Event != "pull.restacked" || a.Actor != "bob" {
		t.Fatalf("audit %+v", a)
	}

	// A conflict: s7's own commit changes what s6's squash changed again
	// on main meanwhile. It's retargeted, not rebased, with the paths.
	branch("s6", "main")
	git.Push(W, "s6", "s6", map[string]string{"c.txt": "6\n"})
	branch("s7", "s6")
	git.Push(W, "s7", "s7", map[string]string{"c.txt": "7\n"})
	p6, p7 := open("s6", "main"), open("s7", "s6")
	git.Push(W, "main", "meanwhile", map[string]string{"c.txt": "m\n"})
	m, err = bob.MergePullWithResponse(ctx, "acme", "widgets", p6.Number, nil, client.MergePull{Method: &squash})
	want(t, "squash s6 with a conflict", m, err, 409) // s6 itself conflicts now
	git.Push(W, "s6", "s6 again", map[string]string{"c.txt": "m\n", "s6.txt": "6\n"})
	m, err = bob.MergePullWithResponse(ctx, "acme", "widgets", p6.Number, nil, client.MergePull{Method: &squash})
	want(t, "squash s6", m, err, 200)
	if g := get(p7.Number); g.Base.Ref != "main" || g.Head.Sha != git.Tip(W, "s7") {
		t.Fatalf("s7 %+v", g)
	}
	tl, err = bob.ListIssueTimelineWithResponse(ctx, "acme", "widgets", p7.Number, nil)
	want(t, "timeline", tl, err, 200)
	found = false
	for _, it := range tl.JSON200.Items {
		if it.Kind == client.TimelineRestacked && it.Data != nil {
			found = (*it.Data)["reason"] == "conflicts"
		}
	}
	if !found {
		t.Fatalf("no conflict noted: %+v", tl.JSON200.Items)
	}

	// Merging a stack: t1 ← t2 ← t3 squashed in one call, bottom first.
	branch("t1", "main")
	git.Push(W, "t1", "t1", map[string]string{"t.txt": "1\n"})
	branch("t2", "t1")
	git.Push(W, "t2", "t2", map[string]string{"t.txt": "2\n"})
	branch("t3", "t2")
	git.Push(W, "t3", "t3", map[string]string{"t.txt": "3\n"})
	q1, q2, q3 := open("t1", "main"), open("t2", "t1"), open("t3", "t2")
	ms, err = bob.MergePullStackWithResponse(ctx, "acme", "widgets", q3.Number, nil, client.MergePullStack{Method: &squash, Sha: ptr("0123456789012345678901234567890123456789")})
	want(t, "a stale sha", ms, err, 409)
	ms, err = bob.MergePullStackWithResponse(ctx, "acme", "widgets", q3.Number, nil, client.MergePullStack{Method: &squash, DeleteBranches: ptr(true)})
	want(t, "merge the stack", ms, err, 200)
	if r := ms.JSON200; len(r.Merged) != 3 || r.Stopped != nil || r.Merged[0].Number != q1.Number || r.Merged[2].Number != q3.Number {
		t.Fatalf("merged %+v", r)
	}
	for _, n := range []int64{q1.Number, q2.Number, q3.Number} {
		if g := get(n); !g.Merged || g.Base.Ref != "main" {
			t.Fatalf("#%d %+v", n, g)
		}
	}
	if git.Tip(W, "t1") != "" || git.Tip(W, "t3") != "" {
		t.Fatal("branches left")
	}
	if a := h.srv.Last(t); a.Event != "pull.stack.merged" || a.Actor != "bob" {
		t.Fatalf("audit %+v", a)
	}

	// A draft in the stack stops it before anything merges.
	branch("u1", "main")
	git.Push(W, "u1", "u1", map[string]string{"u1.txt": "1\n"})
	branch("u2", "u1")
	git.Push(W, "u2", "u2", map[string]string{"u2.txt": "2\n"})
	r1, _ := open("u1", "main"), open("u2", "u1")
	dr, err := bob.UpdatePullWithResponse(ctx, "acme", "widgets", r1.Number, client.UpdatePull{Draft: ptr(true)})
	want(t, "draft u1", dr, err, 200)
	ms, err = alice.MergePullStackWithResponse(ctx, "acme", "widgets", r1.Number+1, nil, client.MergePullStack{})
	want(t, "a draft below", ms, err, 409)
	if code(t, ms.Body) != "draft" || get(r1.Number).Merged {
		t.Fatalf("problem %s", ms.Body)
	}
}

// TestStackStops: a stack merge that fails partway keeps what merged,
// says which pull request stopped it, and leaves the rest open: when one's
// own commits conflict with the base, when gitdb fails a merge, and when
// it fails the restack between two (which the worker then does).
func TestStackStops(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob := h.as(fixture.TokenBob)
	git, W := h.srv.Git, fixture.RepoWidgets
	squash := client.MergeMethodSquash
	get := func(n int64) client.Pull {
		t.Helper()
		r, err := bob.GetPullWithResponse(ctx, "acme", "widgets", n)
		want(t, "get", r, err, 200)
		return *r.JSON200
	}
	// stack opens name1 on main, name2 on name1 and name3 on name2, each
	// adding a file of its own.
	stack := func(name string) (out [3]int64) {
		t.Helper()
		base := "main"
		for n := range out {
			head := name + string(rune('1'+n))
			b, err := bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: head, From: base})
			want(t, "branch "+head, b, err, 201)
			git.Push(W, head, head, map[string]string{head + ".txt": head + "\n"})
			p, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: head, Head: head, Base: base})
			want(t, "open "+head, p, err, 201)
			out[n], base = p.JSON201.Number, head
		}
		return out
	}
	// merge merges the stack, which must stop at the pull request stopped
	// with only the first merged, in the database as in git.
	merge := func(what string, s [3]int64, stopped int64, code string) {
		t.Helper()
		before := git.Tip(W, "main")
		r, err := bob.MergePullStackWithResponse(ctx, "acme", "widgets", s[2], nil, client.MergePullStack{Method: &squash, DeleteBranches: ptr(true)})
		want(t, what, r, err, 200)
		if m := r.JSON200; len(m.Merged) != 1 || m.Merged[0].Number != s[0] || m.Stopped == nil || m.Stopped.Number != stopped || m.Stopped.Code != code {
			t.Fatalf("%s: %s", what, r.Body)
		}
		one := get(s[0])
		if !one.Merged || one.MergeCommitSha == nil || *one.MergeCommitSha != git.Tip(W, "main") || git.Tip(W, "main") == before {
			t.Fatalf("%s: the first %+v", what, one)
		}
		for _, n := range s[1:] {
			if g := get(n); g.Merged || g.Issue.State != client.Open {
				t.Fatalf("%s: #%d %+v", what, n, g)
			}
		}
		if a := h.srv.Last(t); a.Event != "pull.stack.merged" || a.Actor != "bob" {
			t.Fatalf("%s: audit %+v", what, a)
		}
	}

	// b2's own commit adds a file main has since added otherwise.
	s := stack("b")
	git.Push(W, "main", "meanwhile", map[string]string{"b2.txt": "main's\n"})
	merge("a conflict", s, s[1], "restack_failed")
	if g := get(s[1]); g.Base.Ref != "main" || git.Tip(W, "b1") != "" || git.Tip(W, "b2") == "" {
		t.Fatalf("after the conflict %+v", g)
	}

	// gitdb fails the second merge into main.
	s = stack("c")
	merges := 0
	git.FailMerge = func(m server.Merge) error {
		if m.Target == "main" {
			if merges++; merges == 2 {
				return errors.New("gitdb is unavailable")
			}
		}
		return nil
	}
	merge("a failed merge", s, s[1], "internal")
	git.FailMerge = nil
	if g := get(s[1]); g.Base.Ref != "main" || g.Head.Sha != git.Tip(W, "c2") {
		t.Fatalf("c2 wasn't restacked: %+v", g)
	}
	// The rest merges when asked again.
	r, err := bob.MergePullStackWithResponse(ctx, "acme", "widgets", s[2], nil, client.MergePullStack{Method: &squash})
	want(t, "the rest", r, err, 200)
	if m := r.JSON200; len(m.Merged) != 2 || m.Stopped != nil {
		t.Fatalf("the rest %s", r.Body)
	}

	// gitdb fails d2's rebase, after d1 merged: the merge stands, and the
	// worker restacks.
	s = stack("d")
	git.FailMerge = func(m server.Merge) error {
		if m.Target == "d2" {
			return errors.New("gitdb is unavailable")
		}
		return nil
	}
	merge("a failed restack", s, s[1], "not_restacked")
	git.FailMerge = nil
	if g := get(s[1]); g.Base.Ref != "d1" {
		t.Fatalf("d2 moved: %+v", g)
	}
	if n, err := h.srv.Restacks(ctx); err != nil || n != 1 {
		t.Fatalf("restacks %d, %v", n, err)
	}
	if g := get(s[1]); g.Base.Ref != "main" || g.Commits != 1 || g.Head.Sha != git.Tip(W, "d2") {
		t.Fatalf("d2 after the worker %+v", g)
	}
	if g := get(s[2]); g.Base.Ref != "d2" || g.Commits != 1 {
		t.Fatalf("d3 after the worker %+v", g)
	}

	// The first failing merges nothing, and fails the request.
	s = stack("e")
	git.FailMerge = func(server.Merge) error { return errors.New("gitdb is unavailable") }
	r, err = bob.MergePullStackWithResponse(ctx, "acme", "widgets", s[2], nil, client.MergePullStack{Method: &squash})
	want(t, "nothing merged", r, err, 500)
	git.FailMerge = nil
}
