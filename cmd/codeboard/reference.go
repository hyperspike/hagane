package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/reference"
	"github.com/hyperspike/hagane/internal/codeboard/telemetry"
)

const referenceUsage = "usage: codeboard reference fetch [-json] [-sum h1:...] module@version [package...]\n" +
	"       codeboard reference init [-slug public-deps] [-name NAME]\n" +
	"       codeboard reference worker\n" +
	"       codeboard reference advisories import [-ecosystem eco] file.zip ...\n" +
	"       codeboard reference advisories fetch eco ..."

func referenceCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New(referenceUsage)
	}
	switch args[0] {
	case "fetch":
		return referenceFetch(ctx, args[1:])
	case "init":
		return referenceInit(ctx, args[1:])
	case "worker":
		return referenceWorker(ctx)
	case "advisories":
		return referenceAdvisories(ctx, args[1:])
	}
	return errors.New(referenceUsage)
}

// referenceInit sets up the public reference tier (migration 00030): an
// organization with no members, which every authenticated principal reads
// and only codeboard_reference writes, and the service principal the
// reference worker writes as. It needs the operator connection.
func referenceInit(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("reference init", flag.ExitOnError)
	slug := fs.String("slug", "public-deps", "the new organization's slug; it must be free")
	name := fs.String("name", "Public dependencies", "the organization's display name")
	_ = fs.Parse(args)
	return withPool(ctx, func(pool *pgxpool.Pool) error {
		if err := postgres.Migrate(ctx, pool); err != nil {
			return err
		}
		t, created, err := reference.InitTier(ctx, pool, *slug, *name)
		if err != nil {
			return err
		}
		verb := "already set up"
		if created {
			verb = "created"
		}
		fmt.Printf("reference tier %s: organization %s (%s), writer principal %s\n", verb, t.Path, t.OrgID, t.PrincipalID)
		return nil
	})
}

// referenceFetch fetches one Go module version from the configured proxy,
// verifies it against the checksum database, and extracts its library
// packages, as the reference worker will (docs/decisions/reference-graphs.md).
// It writes nothing to a server.
func referenceFetch(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("reference fetch", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "print the module and its extracted files as JSON")
	sum := fs.String("sum", "", "also require this h1: hash, as a go.sum line gives it")
	_ = fs.Parse(args)
	if fs.NArg() == 0 {
		return errors.New("usage: codeboard reference fetch [-json] [-sum h1:...] module@version [package...]")
	}
	modPath, version, ok := strings.Cut(fs.Arg(0), "@")
	if !ok {
		return fmt.Errorf("%q is not module@version", fs.Arg(0))
	}
	cfg, err := reference.ConfigFromEnv()
	if err != nil {
		return err
	}
	f, err := reference.NewGoFetcher(cfg, nil)
	if err != nil {
		return err
	}
	start := time.Now()
	m, err := f.Fetch(ctx, modPath, version, fs.Args()[1:], *sum)
	if err != nil {
		return err
	}
	for _, w := range m.Warnings {
		fmt.Fprintln(os.Stderr, "warning:", w)
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{"extractor": extract.Version, "module": m})
	}
	var nodes, edges int
	for _, file := range m.Files {
		nodes, edges = nodes+len(file.Nodes), edges+len(file.Edges)
	}
	checked := "the proxy only (GOSUMDB off)"
	if m.Verified == reference.VerifiedSumDB {
		checked = m.CheckedBy
	}
	fmt.Printf("%s@%s %s, verified by %s\n", m.Path, m.Version, m.Hash, checked)
	fmt.Printf("%d packages, %d files, %d nodes, %d edges in %s\n", len(m.Packages), len(m.Files), nodes, edges, time.Since(start).Round(time.Millisecond))
	for _, p := range m.Missing {
		fmt.Printf("not in the module: %s\n", p)
	}
	return nil
}

// referenceWorker runs the reference worker: it fetches the public Go
// dependency versions tenants' code uses, ingests them into the reference
// tier, and resolves the uses (docs/decisions/reference-graphs.md). It
// connects as a member of codeboard_reference through
// CODEBOARD_REFERENCE_DATABASE_URL; CODEBOARD_REFERENCE_INTERVAL sets the
// pass interval (default 1m). With CODEBOARD_REFERENCE_FETCH=off it only
// resolves uses against graphs already fetched.
func referenceWorker(ctx context.Context) error {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	interval := time.Minute
	if v := os.Getenv("CODEBOARD_REFERENCE_INTERVAL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return fmt.Errorf("CODEBOARD_REFERENCE_INTERVAL=%q is not a positive duration such as 1m", v)
		}
		interval = d
	}
	cfg, err := reference.ConfigFromEnv()
	if err != nil {
		return err
	}
	metrics, stopTracing, err := startTelemetry(ctx, "reference", logger)
	if err != nil {
		return err
	}
	defer stopTracing()
	return withRuntimePool(ctx, "CODEBOARD_REFERENCE_DATABASE_URL", postgres.RoleReference, telemetry.PGXTracer{Metrics: metrics}, func(pool *pgxpool.Pool) error {
		metrics.RegisterPool(pool, "reference")
		w := &reference.Worker{Pool: pool, Log: logger}
		if cfg.Fetch {
			if w.Advisories, err = reference.AdvisoryConfigFromEnv(); err != nil {
				return err
			}
		}
		if cfg.Enabled(reference.EcosystemGo) {
			f, err := reference.NewGoFetcher(cfg, reference.DBTreeState{Pool: pool, Ctx: ctx})
			if err != nil {
				return err
			}
			w.Fetcher = f
		} else {
			logger.Info("Go fetching is off; resolving against graphs already fetched")
		}
		w.Packages = map[string]reference.PackageFetcher{}
		if cfg.Enabled(reference.EcosystemCargo) {
			f, err := reference.NewCargoFetcher(cfg)
			if err != nil {
				return err
			}
			w.Packages[reference.EcosystemCargo] = f
		}
		if cfg.Enabled(reference.EcosystemNPM) {
			f, err := reference.NewNPMFetcher(cfg)
			if err != nil {
				return err
			}
			w.Packages[reference.EcosystemNPM] = f
		}
		if cfg.Enabled(reference.EcosystemPyPI) {
			f, err := reference.NewPyPIFetcher(cfg)
			if err != nil {
				return err
			}
			w.Packages[reference.EcosystemPyPI] = f
		}
		if cfg.Enabled(reference.EcosystemMaven) {
			f, err := reference.NewMavenFetcher(cfg)
			if err != nil {
				return err
			}
			w.Packages[reference.EcosystemMaven] = f
		}
		if cfg.Enabled(reference.EcosystemNuGet) {
			f, err := reference.NewNuGetFetcher(cfg)
			if err != nil {
				return err
			}
			w.Packages[reference.EcosystemNuGet] = f
		}
		started := time.Now()
		limit := 5*interval + 10*time.Minute
		live := func() error {
			last := w.LastPass()
			if last.IsZero() {
				last = started
			}
			if time.Since(last) > limit {
				return errors.New("no reference pass completed since " + last.UTC().Format(time.RFC3339))
			}
			return nil
		}
		serveOps(ctx, logger, metrics, live, func(ctx context.Context) error { return pool.Ping(ctx) })
		logger.Info("reference worker started", "interval", interval.String())
		return w.Run(ctx, interval)
	})
}

// referenceAdvisories imports OSV bulk zips into the advisory tables
// (docs/decisions/dependency-advisories.md): "import" reads files given,
// for air-gapped installs, and "fetch" downloads ecosystems now, as the
// worker does daily. It connects like the worker, through
// CODEBOARD_REFERENCE_DATABASE_URL.
func referenceAdvisories(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New(referenceUsage)
	}
	fs := flag.NewFlagSet("reference advisories "+args[0], flag.ExitOnError)
	eco := fs.String("ecosystem", "", "the ecosystem the zip is (go, cargo, npm, pypi, maven, nuget), recorded as its source")
	_ = fs.Parse(args[1:])
	if fs.NArg() == 0 || args[0] != "import" && args[0] != "fetch" {
		return errors.New(referenceUsage)
	}
	return withRuntimePool(ctx, "CODEBOARD_REFERENCE_DATABASE_URL", postgres.RoleReference, nil, func(pool *pgxpool.Pool) error {
		tier, err := reference.LoadTier(ctx, pool)
		if err != nil {
			return err
		}
		for _, arg := range fs.Args() {
			var res reference.AdvisoryImport
			if args[0] == "fetch" {
				a, err := reference.AdvisoryConfigFromEnv()
				if err != nil {
					return err
				}
				if a == nil {
					return errors.New("CODEBOARD_ADVISORIES is off")
				}
				if res, err = a.Fetch(ctx, pool, tier, arg); err != nil {
					return err
				}
			} else {
				if *eco == "" {
					return errors.New("-ecosystem is required with import")
				}
				f, err := os.Open(arg)
				if err != nil {
					return err
				}
				st, err := f.Stat()
				if err == nil {
					res, err = reference.ImportAdvisories(ctx, pool, tier, *eco, f, st.Size())
				}
				_ = f.Close()
				if err != nil {
					return err
				}
			}
			fmt.Printf("%s: %d records, %d skipped%s\n", res.Ecosystem, res.Records, res.Skipped,
				map[bool]string{true: " (unchanged)"}[res.Unchanged])
		}
		return nil
	})
}
