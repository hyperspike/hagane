package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/store/pgtest"
)

// TestSetupRoles: a login is created in its group, and setting it again
// changes only its password; hagane_app's login is set (to the password
// every test uses, since roles are shared on the server).
func TestSetupRoles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := pgtest.Shared(t).NewDB(t)
	dir := t.TempDir()
	file := func(name, password string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(password+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	if err := withPool(ctx, d.DSN(""), func(p *pgxpool.Pool) error { return setAppLogin(ctx, p, pgtest.Password) }); err != nil {
		t.Fatal(err)
	}
	if err := d.App.Ping(ctx); err != nil {
		t.Fatalf("hagane_app after setup-roles: %v", err)
	}

	// The graph's groups live in its own database; a group made here stands
	// in for one, and both are dropped after.
	group, user := fmt.Sprintf("sr_group_%d", os.Getpid()), fmt.Sprintf("sr_login_%d", os.Getpid())
	if _, err := d.Super.Exec(ctx, "CREATE ROLE "+group+" NOLOGIN"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Super.Exec(context.Background(), "DROP ROLE IF EXISTS "+user)
		_, _ = d.Super.Exec(context.Background(), "DROP ROLE IF EXISTS "+group)
	})
	login := func(password string) {
		t.Helper()
		cfg, err := pgxpool.ParseConfig(d.DSN(user))
		if err != nil {
			t.Fatal(err)
		}
		cfg.ConnConfig.Password = password
		p, err := pgxpool.NewWithConfig(ctx, cfg)
		if err == nil {
			err = p.Ping(ctx)
			p.Close()
		}
		if err != nil {
			t.Fatalf("log in as %s: %v", user, err)
		}
	}
	gl := graphLogin{group: group, user: user, password: "first"}
	if made, err := ensureLogin(ctx, d.Super, gl); err != nil || !made {
		t.Fatalf("first: made %v, %v", made, err)
	}
	login("first")
	gl.password = "second"
	if made, err := ensureLogin(ctx, d.Super, gl); err != nil || made {
		t.Fatalf("again: made %v, %v", made, err)
	}
	login("second")
	var member bool
	if err := d.Super.QueryRow(ctx, "SELECT pg_has_role($1, $2, 'MEMBER')", user, group).Scan(&member); err != nil || !member {
		t.Errorf("member of %s: %v %v", group, member, err)
	}

	if _, err := parseGraphLogin("app=codeboard_x:" + file("pw", "p")); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"app=Bad:" + file("pw2", "p"), "nope=u:" + file("pw3", "p"), "app=u", "app=u:" + file("empty", "")} {
		if _, err := parseGraphLogin(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
	var out bytes.Buffer
	if err := setupRolesCmd(ctx, nil, &out); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Errorf("no flags: %v", err)
	}
}
