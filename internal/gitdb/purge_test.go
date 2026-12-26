package gitdb_test

import (
	"testing"
)

func TestPurgeRepo(t *testing.T) {
	t.Parallel()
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

func TestEraseUserAndOrg(t *testing.T) {
	t.Parallel()
	g, a := start(t)
	u, err := a.CreateUser(ctx, "leaver")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.EraseUser(ctx, u.ID); err != nil {
		t.Fatalf("erase user: %v", err)
	}
	if _, err := a.GetUser(ctx, "leaver"); err == nil {
		t.Fatal("the erased user is still there")
	}
	if err := a.EraseUser(ctx, u.ID); err != nil {
		t.Fatalf("erase user again: %v", err)
	}

	g.CreateOrg(t, "labs")
	if err := a.EraseOrg(ctx, "labs"); err != nil {
		t.Fatalf("erase org: %v", err)
	}
	if err := a.EraseOrg(ctx, "labs"); err != nil {
		t.Fatalf("erase org again: %v", err)
	}
}
