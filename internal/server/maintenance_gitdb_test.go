package server_test

import (
	"context"
	"testing"

	"github.com/hyperspike/hagane/internal/maintenance"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/store"
)

// fakeGitdb is a Git with gitdb's read-only switch.
type fakeGitdb struct {
	server.Git
	st   server.GitdbState
	sets int
}

func (f *fakeGitdb) GitdbState(context.Context) (server.GitdbState, error) { return f.st, nil }

func (f *fakeGitdb) SetGitdbReadOnly(_ context.Context, on bool, reason string) error {
	f.sets++
	f.st.ReadOnly, f.st.Reason, f.st.Source = on, reason, ""
	if on {
		f.st.Source = "hagane"
	}
	return nil
}

// TestSyncGitdb: gitdb is read-only while the operator's window is, and not
// while draining or for an automatic source; ending the window clears only
// what Hagane set, not an operator's gitdb-admin readonly.
func TestSyncGitdb(t *testing.T) {
	t.Parallel()
	g := &fakeGitdb{}
	srv := server.NewServer(&store.Store{}, g, server.Options{})
	sync := func(st maintenance.State) {
		t.Helper()
		srv.SetMaintenance(maintenance.Fixed(st))
		if err := srv.SyncGitdb(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	sync(maintenance.State{Mode: maintenance.Draining, Source: maintenance.FromOperator, Reason: "upgrade"})
	sync(maintenance.State{Mode: maintenance.ReadOnly, Source: maintenance.FromDatabase})
	if g.st.ReadOnly || g.sets != 0 {
		t.Fatalf("draining, or read-only from the database: %+v", g.st)
	}
	sync(maintenance.State{Mode: maintenance.ReadOnly, Source: maintenance.FromOperator, Reason: "upgrade to 0.43"})
	if !g.st.ReadOnly || g.st.Reason != "upgrade to 0.43" {
		t.Fatalf("read-only: %+v", g.st)
	}
	sync(maintenance.State{Mode: maintenance.ReadOnly, Source: maintenance.FromOperator, Reason: "upgrade to 0.43"})
	if g.sets != 1 {
		t.Fatalf("set again while on: %d", g.sets)
	}
	sync(maintenance.State{})
	if g.st.ReadOnly {
		t.Fatalf("after the window: %+v", g.st)
	}
	g.st = server.GitdbState{ReadOnly: true, Source: "gitdb-admin", Reason: "gitdb upgrade"}
	sync(maintenance.State{})
	if !g.st.ReadOnly {
		t.Fatal("cleared gitdb-admin's read-only")
	}
}
