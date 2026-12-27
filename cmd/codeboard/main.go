// Command codeboard runs the code graph's workers, its operator CLI and its
// local client.
//
// Operator subcommands (migrate, db, embeddings, jobs, graph, reference)
// connect as the operator role (DATABASE_URL) and are trusted by virtue of
// that access. worker connects as the worker role
// (CODEBOARD_WORKER_DATABASE_URL) and refuses to start with a role that
// could bypass row-level security.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/clientcmd"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/version"
)

const usage = `usage: codeboard <command> [flags]

The code graph's tools (docs/design/s5-graph.md). Hagane serves the graph;
this binary runs its workers and the client beside a coding session.

commands:
  migrate                       apply the graph database's migrations
  db create-login               create a login role for a worker, graph, reference or operator
  db stats-setup|top            statement statistics
  worker                        run embedding jobs for the configured model
  embeddings add-model|list|enable|disable
                                manage embedding models and their indexes
  jobs status|dead|retry-dead   inspect the job queue and dead letters, requeue them
  healthcheck                   probe this container's /healthz (Docker HEALTHCHECK)
  version                       print the version
  graph worker|extract          code graph maintenance (CODEBOARD_GRAPH_DATABASE_URL); local extraction
  reference fetch               fetch, verify and extract a Go module version (CODEBOARD_REFERENCE_*)
  client run|sync|watch|mcp     run beside a coding session: index the code graph on commits, serve MCP on stdio

Configuration comes from the environment: DATABASE_URL (operator role),
CODEBOARD_WORKER_DATABASE_URL (worker), and for embeddings CODEBOARD_OLLAMA_URL,
CODEBOARD_EMBEDDING_MODEL and related settings.`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1], os.Args[2:]); err != nil {
		if errors.Is(err, clientcmd.ErrRulesFailed) || errors.Is(err, clientcmd.ErrCheckFailed) {
			os.Exit(1) // the check printed why
		}
		fmt.Fprintln(os.Stderr, "error:", err)
		var ec clientcmd.ExitCoder
		if errors.As(err, &ec) {
			os.Exit(ec.ExitCode())
		}
		os.Exit(1)
	}
}

func run(ctx context.Context, cmd string, args []string) error {
	ctx = access.WithAttribution(ctx, access.Attribution{Channel: "cli", ServerVersion: version.Version})
	switch cmd {
	case "migrate":
		return withPool(ctx, func(pool *pgxpool.Pool) error {
			if err := postgres.Migrate(ctx, pool); err != nil {
				return err
			}
			fmt.Println("migrations applied")
			return nil
		})
	case "db":
		return dbCmd(ctx, args)
	case "worker":
		return workerCmd(ctx, args)
	case "embeddings":
		return embeddingsCmd(ctx, args)
	case "jobs":
		return jobsCmd(ctx, args)
	case "graph":
		return graphCmd(ctx, args)
	case "reference":
		return referenceCmd(ctx, args)
	case "client":
		return clientcmd.Main(ctx, clientcmd.Codeboard, args)
	case "healthcheck":
		return healthcheck(ctx, args)
	case "version":
		fmt.Println(version.Version)
		return nil
	case "help", "-h", "--help":
		fmt.Println(usage)
		return nil
	}
	return fmt.Errorf("unknown command %q\n%s", cmd, usage)
}

// withPool connects as the operator (DATABASE_URL) and refuses a role that
// is neither a superuser nor a member of codeboard_operator: operator
// commands would otherwise silently see nothing under RLS.
func withPool(ctx context.Context, fn func(*pgxpool.Pool) error) error {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return errors.New("DATABASE_URL is not set")
	}
	pool, err := postgres.Open(ctx, url)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := postgres.CheckOperatorRole(ctx, pool); err != nil {
		return err
	}
	return fn(pool)
}

// withRuntimePool connects a runtime role from envKey and checks it with
// postgres.CheckRuntimeRole. There is no fallback to DATABASE_URL: the
// operator role would bypass the policies serve and worker depend on.
func withRuntimePool(ctx context.Context, envKey, role string, tracer pgx.QueryTracer, fn func(*pgxpool.Pool) error) error {
	url := os.Getenv(envKey)
	if url == "" {
		return fmt.Errorf("%s is not set; create a login role with `codeboard db create-login` (see docs/decisions/rls.md)", envKey)
	}
	pool, err := postgres.OpenWithTracer(ctx, url, tracer)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := postgres.CheckRuntimeRole(ctx, pool, role); err != nil {
		return err
	}
	if err := postgres.CheckSchema(ctx, pool); err != nil {
		return err
	}
	return fn(pool)
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
