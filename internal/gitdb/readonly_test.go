package gitdb_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/server"
)

// TestGitdbReadOnly: Hagane's window turns gitdb's own read-only on, which
// refuses gitdb's writes with the reason, and GetVersion reports it with the
// schema; Hagane turning it off clears it.
func TestGitdbReadOnly(t *testing.T) {
	t.Parallel()
	_, a := start(t)
	st, err := a.GitdbState(ctx)
	if err != nil || st.ReadOnly || st.Schema < 46 || st.BinarySchema != st.Schema || st.Version == "" {
		t.Fatalf("before: %+v %v", st, err)
	}
	if err := a.SetGitdbReadOnly(ctx, true, "upgrade to 0.43"); err != nil {
		t.Fatal(err)
	}
	if st, err = a.GitdbState(ctx); err != nil || !st.ReadOnly || st.Source != "hagane" || st.Reason != "upgrade to 0.43" {
		t.Fatalf("on: %+v %v", st, err)
	}
	time.Sleep(2500 * time.Millisecond) // gitdb's router caches the switch
	_, err = a.CreateRepo(ctx, server.NewRepo{ID: uuid.NewString(), Org: "acme", Name: "during", ObjectFormat: "sha1", DefaultBranch: "main"})
	if err == nil || !strings.Contains(err.Error(), "upgrade to 0.43") {
		t.Fatalf("a write while read-only: %v", err)
	}
	if err := a.SetGitdbReadOnly(ctx, false, ""); err != nil {
		t.Fatal(err)
	}
	if st, err = a.GitdbState(ctx); err != nil || st.ReadOnly {
		t.Fatalf("off: %+v %v", st, err)
	}
}
