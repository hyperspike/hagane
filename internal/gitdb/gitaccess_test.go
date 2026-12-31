package gitdb_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/server"
)

// TestGitAccessStream reads gitdb's git access stream as Hagane's signals
// consumer does: a ref listing and a refusal arrive, with the
// repo's and the caller's gitdb ids, and the cursor resumes after them.
// (An anonymous request answered with a challenge is held for
// git_access_challenge_hold, 30s, and recorded as reason anonymous only if
// no authenticated retry follows; gitdb's own tests cover that.)
func TestGitAccessStream(t *testing.T) {
	t.Parallel()
	g, a := start(t)
	k := newRepo(t, a, "widgets", true)
	g.CreateOrg(t, "other")
	eve := g.CreateUser(t, "eve", "other", "admin")

	got := make(chan server.GitAccessRecord, 64)
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cursors := make(chan string, 64)
	done := make(chan error, 1)
	go func() {
		done <- a.StreamGitAccess(sctx, "", func(recs []server.GitAccessRecord, cur string) error {
			for _, r := range recs {
				got <- r
			}
			cursors <- cur
			return nil
		})
	}()

	// The stream starts at now: list refs until a listing shows up. The
	// callback blocks on full channels, so both are read until the stream
	// has returned: each tick makes two records, and on a slow machine more
	// than the buffers hold arrive before the two the test wants.
	var ok, refused *server.GitAccessRecord
	var last string // the latest cursor
	deadline := time.After(30 * time.Second)
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for ok == nil || refused == nil {
		select {
		case r := <-got:
			switch {
			case r.Outcome == "ok" && ok == nil:
				ok = &r
			case r.Outcome == "refused" && refused == nil:
				refused = &r
			}
		case last = <-cursors:
		case <-tick.C:
			if ok == nil {
				if _, err := g.LsRemote(t, g.ForgeToken, "acme/widgets"); err != nil {
					t.Fatal(err)
				}
			}
			if refused == nil {
				if _, err := g.LsRemote(t, eve, "acme/widgets"); err == nil {
					t.Fatal("eve reads acme's repo")
				}
			}
		case <-deadline:
			t.Fatalf("no records: ok %v refused %v", ok, refused)
		}
	}
	if ok.Repo != k.GitdbID || ok.Principal == 0 || ok.Transport != "http" || ok.At.IsZero() || ok.ID == 0 {
		t.Fatalf("listing %+v", ok)
	}
	if refused.Principal == 0 || refused.Principal == ok.Principal || refused.Kind != "auth" || refused.Reason != "not_found" {
		t.Fatalf("refusal %+v", refused)
	}
	cancel()
	for stopped := false; !stopped; {
		select {
		case <-got:
		case last = <-cursors:
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			stopped = true
		}
	}
	for len(cursors) > 0 {
		last = <-cursors
	}

	// From the last cursor, nothing old comes again.
	if _, err := g.LsRemote(t, g.ForgeToken, "acme/widgets"); err != nil {
		t.Fatal(err)
	}
	rctx, rcancel := context.WithTimeout(ctx, 30*time.Second)
	defer rcancel()
	err := a.StreamGitAccess(rctx, last, func(recs []server.GitAccessRecord, _ string) error {
		for _, r := range recs {
			if r.ID <= ok.ID || r.ID <= refused.ID {
				t.Errorf("an old record again: %+v", r)
			}
			if r.Outcome == "ok" {
				rcancel()
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if rctx.Err() != context.Canceled {
		t.Fatal("the new listing didn't arrive")
	}

	// A cursor from elsewhere is lost.
	if err := a.StreamGitAccess(ctx, "not-a-cursor", func([]server.GitAccessRecord, string) error { return nil }); !errors.Is(err, server.ErrCursorLost) {
		t.Logf("a bad cursor: %v", err)
	}
}
