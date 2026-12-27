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

	"github.com/hyperspike/hagane/internal/codeboard/embeddings"
	graphdb "github.com/hyperspike/hagane/internal/codeboard/postgres"
)

// graphCmd is the code graph database's setup, as codeboard's db
// create-login and embeddings add-model do it, so a deployment of Hagane
// needs no codeboard binary. Both run as the database's schema owner
// (HAGANE_GRAPH_MIGRATE_DATABASE_URL), after hagane migrate:
//
//	hagane graph create-login --role app|worker|graph|reference --user NAME
//	                          a login in the role's group; the password is
//	                          HAGANE_GRAPH_NEW_LOGIN_PASSWORD, or one made
//	                          up and printed once
//	hagane graph add-model --name NAME [--dimensions N]
//	                          register an embedding model, building its index
func graphCmd(ctx context.Context, args []string) error {
	usage := errors.New("usage: hagane graph create-login --role app|worker|graph|reference --user NAME | graph add-model --name NAME [--dimensions N] | graph advisories fetch|import ...")
	if len(args) == 0 {
		return usage
	}
	if args[0] == "advisories" {
		return graphAdvisories(ctx, args[1:], os.Stdout)
	}
	dsn := os.Getenv("HAGANE_GRAPH_MIGRATE_DATABASE_URL")
	if dsn == "" {
		return errors.New("hagane graph: set HAGANE_GRAPH_MIGRATE_DATABASE_URL to the graph database's schema owner")
	}
	switch args[0] {
	case "create-login":
		return graphCreateLogin(ctx, dsn, args[1:])
	case "add-model":
		return graphAddModel(ctx, dsn, args[1:])
	}
	return usage
}

var graphLoginName = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

func graphCreateLogin(ctx context.Context, dsn string, args []string) error {
	fs := flag.NewFlagSet("graph create-login", flag.ContinueOnError)
	role := fs.String("role", "", "app (hagane serve), worker (embeddings), graph (analytics) or reference (dependency graphs)")
	user := fs.String("user", "", "the login role to create")
	if err := fs.Parse(args); err != nil {
		return err
	}
	groups := map[string]string{"app": graphdb.RoleApp, "worker": graphdb.RoleWorker, "graph": graphdb.RoleGraph,
		"reference": graphdb.RoleReference}
	group, ok := groups[*role]
	if !ok {
		return errors.New("--role must be app, worker, graph or reference")
	}
	if !graphLoginName.MatchString(*user) {
		return errors.New("--user must be a lowercase identifier")
	}
	password, made := os.Getenv("HAGANE_GRAPH_NEW_LOGIN_PASSWORD"), false
	if password == "" {
		password, made = newSecret(), true
	}
	pool, err := graphdb.Open(ctx, dsn)
	if err != nil {
		return fmt.Errorf("graph database: %w", err)
	}
	defer pool.Close()
	// The name is checked above, and the password goes through format(%L)
	// on the server, never into the statement's text here.
	var stmt string
	if err := pool.QueryRow(ctx, "SELECT format('CREATE ROLE %I LOGIN NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE PASSWORD %L IN ROLE %I', $1::text, $2::text, $3::text)",
		*user, password, group).Scan(&stmt); err != nil {
		return err
	}
	if _, err := pool.Exec(ctx, stmt); err != nil {
		return fmt.Errorf("create role: %w", err)
	}
	fmt.Fprintf(os.Stderr, "created login role %s in %s\n", *user, group)
	if made {
		fmt.Fprintln(os.Stderr, "its password, shown once:")
		fmt.Println(password)
	}
	return nil
}

func graphAddModel(ctx context.Context, dsn string, args []string) error {
	fs := flag.NewFlagSet("graph add-model", flag.ContinueOnError)
	name := fs.String("name", "", "the model's name, as the provider knows it")
	dims := fs.Int("dimensions", 0, "its vector's dimensions (needed unless the model is a known one)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	m := embeddings.Model{Name: *name, Dimensions: *dims}
	if known, ok := embeddings.KnownModel(*name); ok && *dims == 0 {
		m = known.Model
	}
	if m.Name == "" || m.Dimensions == 0 {
		return errors.New("--name is required, and --dimensions too for a model hagane doesn't know")
	}
	pool, err := graphdb.Open(ctx, dsn)
	if err != nil {
		return fmt.Errorf("graph database: %w", err)
	}
	defer pool.Close()
	if err := embeddings.AddModel(ctx, pool, m, true); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "registered %s (%d dimensions); the embedding worker backfills existing graphs\n", m.Name, m.Dimensions)
	return nil
}

// newSecret is 24 random bytes, URL-safe.
func newSecret() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	return base64.RawURLEncoding.EncodeToString(b)
}
