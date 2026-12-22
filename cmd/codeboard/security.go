package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"os"
	"regexp"
	"strconv"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/postgres"
)

func envFloat(key string, def float64) (float64, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return f, nil
}

var loginName = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// dbCmd manages database login roles. It needs a role that may create roles
// (CREATEROLE or superuser), typically the cluster administrator.
func dbCmd(ctx context.Context, args []string) error {
	switch {
	case len(args) > 0 && args[0] == "stats-setup":
		return withPool(ctx, func(pool *pgxpool.Pool) error { return dbStatsSetup(ctx, pool) })
	case len(args) > 0 && args[0] == "top":
		return withPool(ctx, func(pool *pgxpool.Pool) error { return dbTop(ctx, pool, args[1:]) })
	case len(args) == 0 || args[0] != "create-login":
		return errors.New("usage: codeboard db create-login --role app|worker|graph|reference|operator|observer --user NAME\n" +
			"       codeboard db stats-setup   (statement measurement extensions and the observer role; superuser)\n" +
			"       codeboard db top [--limit N] [--advise] [--reset]")
	}
	fs := flag.NewFlagSet("db create-login", flag.ExitOnError)
	role := fs.String("role", "", "app (serve), worker (embeddings), graph (graph worker), reference (reference worker), "+
		"operator, or observer (statement statistics; after db stats-setup) (required)")
	user := fs.String("user", "", "login role name to create (required)")
	_ = fs.Parse(args[1:])
	groups := map[string]string{"app": postgres.RoleApp, "worker": postgres.RoleWorker, "graph": postgres.RoleGraph,
		"reference": postgres.RoleReference, "operator": postgres.RoleOperator, "observer": observerRole}
	group, ok := groups[*role]
	if !ok {
		return errors.New("--role must be app, worker, graph, reference, operator or observer")
	}
	if !loginName.MatchString(*user) {
		return errors.New("--user must be a lowercase identifier")
	}
	password := os.Getenv("CODEBOARD_NEW_LOGIN_PASSWORD")
	generated := password == ""
	if generated {
		b := make([]byte, 24)
		if _, err := rand.Read(b); err != nil {
			return err
		}
		password = base64.RawURLEncoding.EncodeToString(b)
	}
	return withPool(ctx, func(pool *pgxpool.Pool) error {
		// The group roles come from migration 00003,
		// so a fresh database is migrated first, as init does.
		if err := postgres.Migrate(ctx, pool); err != nil {
			return err
		}
		// Identifiers are validated above; the password is passed as a
		// literal through format(%L) on the server, never concatenated.
		var stmt string
		if err := pool.QueryRow(ctx, "SELECT format('CREATE ROLE %I LOGIN NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE PASSWORD %L IN ROLE %I', $1::text, $2::text, $3::text)",
			*user, password, group).Scan(&stmt); err != nil {
			return err
		}
		if _, err := pool.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("create role: %w", err)
		}
		fmt.Fprintf(os.Stderr, "created login role %s in %s\n", *user, group)
		if generated {
			fmt.Fprintln(os.Stderr, "generated password (shown once; store it in a Kubernetes Secret):")
			fmt.Println(password)
		}
		return nil
	})
}
