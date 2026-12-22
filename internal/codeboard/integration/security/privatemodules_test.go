package security

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/reference"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

// TestPrivateModulePatterns: an organization's private module patterns
// (migration 00032) are set only by its admins, read by its members,
// hidden from other organizations, and read in full only by the reference
// worker.
func TestPrivateModulePatterns(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	s := reference.NewPrivateModulesSettings(w.db.App)

	got, err := s.Set(ctx, &w.owner, testdb.OrgID("acme"), " github.com/acme/* , ,*.corp.example ")
	if err != nil || got != "github.com/acme/*,*.corp.example" {
		t.Fatalf("root maintainer sets patterns: %q %v", got, err)
	}
	for _, c := range []struct {
		name string
		p    access.Caller
		org  uuid.UUID
	}{
		{"an admin of a repo only", w.paymentsMaint, testdb.OrgID("acme")},
		{"a writer", w.billingWriter, testdb.OrgID("acme")},
		{"another organization's owner", w.globexOwner, testdb.OrgID("acme")},
		{"nobody", w.nobody, testdb.OrgID("acme")},
	} {
		if _, err := s.Set(ctx, &c.p, c.org, "github.com/evil/*"); err == nil {
			t.Errorf("%s changed acme's private modules", c.name)
		}
	}
	var ve *access.ValidationError
	if _, err := s.Set(ctx, &w.owner, testdb.OrgID("acme"), "github.com/[acme"); !errors.As(err, &ve) {
		t.Errorf("an invalid glob: %v", err)
	}

	// Members anywhere in the organization read them; others do not.
	for _, p := range []access.Caller{w.paymentsReader, w.teamReader, w.orgOnly} {
		if v, err := s.Get(ctx, &p, testdb.OrgID("acme")); err != nil || v != "github.com/acme/*,*.corp.example" {
			t.Errorf("%s reads %q, %v", p.DisplayName, v, err)
		}
	}
	if v, err := s.Get(ctx, &w.globexOwner, testdb.OrgID("acme")); err == nil && v != "" {
		t.Errorf("globex reads acme's private modules: %q", v)
	}
	if n := w.count(w.globexOwner, `SELECT count(*) FROM org_private_modules`); n != 0 {
		t.Errorf("globex sees %d organizations' patterns", n)
	}

	// The reference worker reads every organization's, and decides by them.
	if _, err := reference.NewPrivateModulesSettings(w.db.Operator).Set(ctx, nil, testdb.OrgID("globex"), "example.com/globex"); err != nil {
		t.Fatal(err)
	}
	all, err := reference.LoadPrivateModules(ctx, w.db.Reference)
	if err != nil || len(all) != 2 {
		t.Fatalf("reference role reads %d organizations' patterns: %v", len(all), err)
	}
	for mod, want := range map[string]bool{
		"github.com/acme/secret": true, "github.com/acme/secret/v2": true, "git.corp.example/x": true,
		"example.com/globex": true, "example.com/globex/sub": true, "example.com/globexx": false, "github.com/spf13/cobra": false,
	} {
		if all.Private(mod) != want {
			t.Errorf("Private(%s) = %v", mod, !want)
		}
	}
	if _, err := w.db.Reference.Exec(ctx, `UPDATE org_private_modules SET patterns = '*'`); err == nil {
		t.Error("the reference role changed patterns")
	}

	// Clearing removes them.
	if got, err := s.Set(ctx, &w.owner, testdb.OrgID("acme"), ""); err != nil || got != "" {
		t.Fatalf("clear: %q %v", got, err)
	}
	if v, _ := s.Get(ctx, &w.owner, testdb.OrgID("acme")); v != "" {
		t.Errorf("after clearing: %q", v)
	}
}
