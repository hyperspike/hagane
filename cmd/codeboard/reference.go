package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"vouchersecurity.com/codeboard/internal/extract"
	"vouchersecurity.com/codeboard/internal/postgres"
	"vouchersecurity.com/codeboard/internal/reference"
)

const referenceUsage = "usage: codeboard reference fetch [-json] [-sum h1:...] module@version [package...]\n" +
	"       codeboard reference init [-slug public-deps] [-name NAME]"

func referenceCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New(referenceUsage)
	}
	switch args[0] {
	case "fetch":
		return referenceFetch(ctx, args[1:])
	case "init":
		return referenceInit(ctx, args[1:])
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
