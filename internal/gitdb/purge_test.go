package gitdb_test

import (
	"testing"
)

func TestPurgeRepo(t *testing.T) {
	_, a := start(t)
	k := newRepo(t, a, "doomed", true)
	if err := a.RenameRepo(ctx, k, "deleted-"+k.ID, 0); err != nil {
		t.Fatal(err)
	}
	if err := a.PurgeRepo(ctx, k.GitdbID); err != nil {
		t.Fatalf("purge: %v", err)
	}
	// It had main (auto-init); now nothing answers for its id.
	if _, ok, err := a.Branch(ctx, k, "main"); err == nil && ok {
		t.Fatal("the purged repo still answers")
	}
	// Again, as after a crash between gitdb and Hagane: already gone.
	if err := a.PurgeRepo(ctx, k.GitdbID); err != nil {
		t.Fatalf("purge again: %v", err)
	}
	// Its name is free.
	newRepo(t, a, "doomed", false)
}
