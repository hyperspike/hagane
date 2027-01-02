package main

// hagane setup-roles gives the roles migrations make NOLOGIN their logins,
// with passwords from files: what deploy/compose/setup.sh does in SQL, so
// an installer (forge-operator's Job) needs no psql. Run after hagane
// migrate, as the schema owners; running it again only sets the passwords.
//
//	hagane setup-roles --app-password-file FILE
//	                   [--graph-login app|worker|graph|reference=USER:FILE ...]
//
// --app-password-file is hagane_app's, set in Hagane's database
// (HAGANE_MIGRATE_DATABASE_URL) and, when it is on another server, the
// signals database. Each --graph-login is a login in one of the graph's
// groups (HAGANE_GRAPH_MIGRATE_DATABASE_URL), created, or its password and
// group set when it exists.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	graphdb "github.com/hyperspike/hagane/internal/codeboard/postgres"
)

const setupRolesUsage = "usage: hagane setup-roles --app-password-file FILE [--graph-login app|worker|graph|reference=USER:FILE ...]"

// graphLogin is one --graph-login.
type graphLogin struct{ group, user, password string }

type graphLogins []string

func (g *graphLogins) String() string     { return strings.Join(*g, ",") }
func (g *graphLogins) Set(v string) error { *g = append(*g, v); return nil }

func setupRolesCmd(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("setup-roles", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	appFile := fs.String("app-password-file", "", "hagane_app's password")
	var logins graphLogins
	fs.Var(&logins, "graph-login", "a graph login, ROLE=USER:FILE (repeatable)")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || (*appFile == "" && len(logins) == 0) {
		return errors.New(setupRolesUsage)
	}
	var graph []graphLogin
	for _, l := range logins {
		gl, err := parseGraphLogin(l)
		if err != nil {
			return err
		}
		graph = append(graph, gl)
	}
	if *appFile != "" {
		password, err := readPassword(*appFile)
		if err != nil {
			return err
		}
		dsn, err := env("HAGANE_MIGRATE_DATABASE_URL")
		if err != nil {
			return err
		}
		dsns := []string{dsn}
		if s, err := signalsDSN("HAGANE_SIGNALS_MIGRATE_DATABASE_URL", dsn); err != nil {
			return err
		} else if s != "" && !sameServer(s, dsn) {
			dsns = append(dsns, s)
		}
		for _, d := range dsns {
			if err := withPool(ctx, d, func(p *pgxpool.Pool) error { return setAppLogin(ctx, p, password) }); err != nil {
				return err
			}
		}
		_, _ = fmt.Fprintln(out, "hagane_app: login set")
	}
	if len(graph) > 0 {
		dsn, err := env("HAGANE_GRAPH_MIGRATE_DATABASE_URL")
		if err != nil {
			return err
		}
		pool, err := graphdb.Open(ctx, dsn)
		if err != nil {
			return fmt.Errorf("graph database: %w", err)
		}
		defer pool.Close()
		for _, gl := range graph {
			made, err := ensureLogin(ctx, pool, gl)
			if err != nil {
				return err
			}
			verb := "password set"
			if made {
				verb = "created"
			}
			_, _ = fmt.Fprintf(out, "%s (%s): %s\n", gl.user, gl.group, verb)
		}
	}
	return nil
}

// parseGraphLogin reads ROLE=USER:FILE, the role one of create-login's.
func parseGraphLogin(v string) (graphLogin, error) {
	role, rest, ok1 := strings.Cut(v, "=")
	user, file, ok2 := strings.Cut(rest, ":")
	if !ok1 || !ok2 || file == "" {
		return graphLogin{}, fmt.Errorf("--graph-login %q: want ROLE=USER:FILE", v)
	}
	groups := map[string]string{"app": graphdb.RoleApp, "worker": graphdb.RoleWorker, "graph": graphdb.RoleGraph,
		"reference": graphdb.RoleReference}
	group, ok := groups[role]
	if !ok {
		return graphLogin{}, fmt.Errorf("--graph-login %q: the role must be app, worker, graph or reference", v)
	}
	if !graphLoginName.MatchString(user) {
		return graphLogin{}, fmt.Errorf("--graph-login %q: the user must be a lowercase identifier", v)
	}
	password, err := readPassword(file)
	if err != nil {
		return graphLogin{}, err
	}
	return graphLogin{group: group, user: user, password: password}, nil
}

// readPassword is a file's password, without its trailing newline.
func readPassword(file string) (string, error) {
	b, err := os.ReadFile(file) // #nosec G304 -- a password file the operator names with a flag
	if err != nil {
		return "", err
	}
	p := strings.TrimRight(string(b), "\r\n")
	if p == "" {
		return "", fmt.Errorf("%s is empty", file)
	}
	return p, nil
}

func withPool(ctx context.Context, dsn string, f func(*pgxpool.Pool) error) error {
	p, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer p.Close()
	return f(p)
}

// sameServer says whether two DSNs reach one Postgres server, where roles
// are shared.
func sameServer(a, b string) bool {
	ca, err1 := pgx.ParseConfig(a)
	cb, err2 := pgx.ParseConfig(b)
	return err1 == nil && err2 == nil && ca.Host == cb.Host && ca.Port == cb.Port
}

// setAppLogin lets hagane_app, which migrations make, log in. Names are
// fixed and the password goes through format(%L) on the server.
func setAppLogin(ctx context.Context, p *pgxpool.Pool, password string) error {
	var stmt string
	if err := p.QueryRow(ctx, "SELECT format('ALTER ROLE hagane_app LOGIN PASSWORD %L', $1::text)", password).Scan(&stmt); err != nil {
		return err
	}
	if _, err := p.Exec(ctx, stmt); err != nil {
		return fmt.Errorf("hagane_app: %w (has hagane migrate run?)", err)
	}
	return nil
}

// ensureLogin creates gl's login in its group, or sets its password and
// group when it exists. It says whether it made it.
func ensureLogin(ctx context.Context, p *pgxpool.Pool, gl graphLogin) (bool, error) {
	var exists bool
	if err := p.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)", gl.user).Scan(&exists); err != nil {
		return false, err
	}
	// Each query takes only the values it formats: Postgres can't type a
	// parameter a statement doesn't use.
	type query struct {
		sql  string
		args []any
	}
	stmts := []query{{"SELECT format('CREATE ROLE %I LOGIN NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE PASSWORD %L IN ROLE %I', $1::text, $2::text, $3::text)",
		[]any{gl.user, gl.password, gl.group}}}
	if exists {
		stmts = []query{{"SELECT format('ALTER ROLE %I LOGIN PASSWORD %L', $1::text, $2::text)", []any{gl.user, gl.password}},
			{"SELECT format('GRANT %I TO %I', $1::text, $2::text)", []any{gl.group, gl.user}}}
	}
	for _, q := range stmts {
		var stmt string
		if err := p.QueryRow(ctx, q.sql, q.args...).Scan(&stmt); err != nil {
			return false, err
		}
		if _, err := p.Exec(ctx, stmt); err != nil {
			return false, fmt.Errorf("%s: %w", gl.user, err)
		}
	}
	return !exists, nil
}
