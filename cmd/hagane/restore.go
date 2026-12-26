package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/cache"
	"github.com/hyperspike/hagane/internal/gitdb"
	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/restore"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store"
)

// restoreCmd is hagane restore save-tail and reconcile
// (docs/design/backup-restore.md §3, §6).
func restoreCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: hagane restore save-tail|reconcile --cut <name> ...")
	}
	switch args[0] {
	case "save-tail":
		return saveTailCmd(ctx, args[1:])
	case "reconcile":
		return reconcileCmd(ctx, args[1:])
	}
	return fmt.Errorf("hagane restore: %q isn't save-tail or reconcile", args[0])
}

// restoreBucket is the anchor bucket, or nil (not a nil *S3) without one.
func restoreBucket(ctx context.Context) (restore.Bucket, error) {
	s, err := anchorStore(ctx)
	if err != nil || s == nil {
		return nil, err
	}
	return s, nil
}

func saveTailCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("save-tail", flag.ContinueOnError)
	cut := fs.String("cut", "", "the cut the databases will be restored to")
	out := fs.String("out", "", "where to write the tail too (default hagane-tail-<cut>.json)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *cut == "" {
		return errors.New("usage: hagane restore save-tail --cut <name> [--out <file>]")
	}
	if *out == "" {
		*out = "hagane-tail-" + *cut + ".json"
	}
	_, window, err := backupConfig()
	if err != nil {
		return err
	}
	dsn, err := env("HAGANE_DATABASE_URL")
	if err != nil {
		return err
	}
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	var sigPool *pgxpool.Pool
	if sigs, closeSignals, err := openSignals(ctx, dsn); err != nil {
		slog.Warn("restore: the signals database can't be read; the tail has no signals", "err", err)
	} else {
		defer closeSignals()
		if sigs != nil {
			sigPool = sigs.Pool
		}
	}
	now := time.Now()
	t, err := restore.SaveTail(ctx, pool, sigPool, *cut, now)
	if err != nil {
		return err
	}
	body, err := json.Marshal(t)
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, body, 0o600); err != nil {
		return err
	}
	fmt.Printf("saved %d audit records and %d signals from %s on to %s\n", len(t.Audit), len(t.Signals),
		t.Since.UTC().Format(time.RFC3339), *out)
	if t.SignalsError != "" {
		fmt.Printf("signals: %s\n", t.SignalsError)
	}
	b, err := restoreBucket(ctx)
	if err != nil {
		return fmt.Errorf("the anchor bucket: %w (the tail is in %s)", err, *out)
	}
	if b == nil {
		fmt.Println("no HAGANE_AUDIT_ANCHOR_BUCKET: keep that file; reconcile needs it (--tail)")
		return nil
	}
	loc, err := b.Put(ctx, restore.TailKey(*cut, now), body, now.Add(window+24*time.Hour))
	if err != nil {
		return fmt.Errorf("the anchor bucket: %w (the tail is in %s)", err, *out)
	}
	fmt.Printf("and to %s, locked for the window\n", loc)
	return nil
}

func reconcileCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("reconcile", flag.ContinueOnError)
	cut := fs.String("cut", "", "the cut the databases were restored to")
	tailFile := fs.String("tail", "", "save-tail's file (default: the newest in the anchor bucket)")
	dry := fs.Bool("dry-run", false, "find and report, and change nothing")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *cut == "" {
		return errors.New("usage: hagane restore reconcile --cut <name> [--tail <file>] [--dry-run] [--json]")
	}
	dsn, err := env("HAGANE_DATABASE_URL")
	if err != nil {
		return err
	}
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	o := restore.Options{Cut: *cut, Pool: pool, DryRun: *dry}
	seal, err := secrets.FromEnv()
	if err != nil {
		return err
	}
	// Every issuer's keys are retired (§5), the registry's only where
	// there's a registry.
	o.Keys = map[string]restore.Keys{
		"hagane":  issuer.New(pool, issuer.Options{Keys: issuerKeys(seal, pool)}),
		"actions": actions.NewOIDCIssuer(pool, "", actionsKeys(seal, pool), nil),
	}
	if os.Getenv("HAGANE_REGISTRY_STORAGE_URL") != "" {
		o.Keys["registry"] = issuer.New(pool, issuer.Options{Keys: registryKeys(seal, pool)})
	}
	sigs, closeSignals, err := openSignals(ctx, dsn)
	if err != nil {
		return err
	}
	defer closeSignals()
	if sigs != nil {
		o.Signals = sigs.Pool
	}
	if gdsn := os.Getenv("HAGANE_GRAPH_DATABASE_URL"); gdsn != "" {
		gp, err := pgxpool.New(ctx, gdsn)
		if err != nil {
			return fmt.Errorf("graph database: %w", err)
		}
		defer gp.Close()
		o.Graph = gp
	}
	if os.Getenv("HAGANE_GITDB_ADDR") != "" {
		g, err := dialGitdb(nil)
		if err != nil {
			return err
		}
		defer g.Close()
		o.Git = gitdb.Restore{G: g}
		// gitdb asks Hagane about every request, and no server runs during
		// a restore, so reconcile answers it while it works.
		if l := os.Getenv("HAGANE_AUTHZ_LISTEN"); l != "" {
			stop, err := serveAuthz(ctx, pool, l, g, nil)
			if err != nil {
				return err
			}
			defer stop()
		}
	}
	blobs, err := blobstore.FromEnv(ctx)
	if err != nil {
		return err
	}
	if l, ok := blobs.(blobstore.Lister); ok {
		o.Blobs = l
	}
	var flush []*cache.Cache
	for _, prefix := range []string{"HAGANE_VALKEY", "HAGANE_VALKEY_CACHE"} {
		cfg := cache.ConfigFromEnvPrefix(prefix)
		if cfg.URL == "" {
			continue
		}
		c, err := cache.Open(ctx, cfg)
		if err != nil {
			return fmt.Errorf("%s_URL: %w", prefix, err)
		}
		defer c.Close()
		flush = append(flush, c)
	}
	if len(flush) > 0 {
		o.Valkey = caches(flush)
	}
	if o.Bucket, err = restoreBucket(ctx); err != nil {
		return err
	}
	switch {
	case *tailFile != "":
		body, err := os.ReadFile(*tailFile)
		if err != nil {
			return err
		}
		if o.Tail, err = restore.ParseTail(body); err != nil {
			return err
		}
		o.TailLocation = *tailFile
	case o.Bucket != nil:
		t, key, err := restore.LatestTail(ctx, o.Bucket, *cut)
		switch {
		case errors.Is(err, restore.ErrNoTail):
			slog.Warn("restore: no tail was saved for this cut; going ahead without one, as decided")
		case err != nil:
			return fmt.Errorf("the saved tail: %w", err)
		default:
			o.Tail, o.TailLocation = t, key
		}
	default:
		slog.Warn("restore: no --tail and no anchor bucket; going ahead without a tail")
	}
	if o.Tail != nil && o.Tail.Cut != *cut {
		return fmt.Errorf("the tail is for cut %s, not %s", o.Tail.Cut, *cut)
	}
	rep, err := restore.Reconcile(ctx, o)
	if rep != nil {
		if *asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(rep)
		} else {
			printReport(os.Stdout, rep)
		}
	}
	if err != nil {
		return err
	}
	if rep.Failed() {
		return errors.New("some steps failed: fix them and run reconcile again; it settles only what's still to settle")
	}
	return nil
}

// caches empties several Valkeys as one.
type caches []*cache.Cache

func (cs caches) DeletePrefix(ctx context.Context, prefix string) (int64, error) {
	var n int64
	for _, c := range cs {
		d, err := c.DeletePrefix(ctx, prefix)
		n += d
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

func printReport(out io.Writer, rep *restore.Report) {
	mode := ""
	if rep.DryRun {
		mode = " (dry run: nothing changed)"
	}
	_, _ = fmt.Fprintf(out, "reconcile to %s%s, tail: %s\n", rep.Cut, mode, rep.Tail)
	for _, s := range rep.Steps {
		_, _ = fmt.Fprintf(out, "\n%s\n", s.Name)
		for _, l := range s.Found {
			_, _ = fmt.Fprintf(out, "  found: %s\n", l)
		}
		for _, l := range s.Did {
			_, _ = fmt.Fprintf(out, "  did:   %s\n", l)
		}
		for k, n := range s.Counts {
			if n > 200 {
				_, _ = fmt.Fprintf(out, "  (%d %s in all)\n", n, k)
			}
		}
		if s.Error != "" {
			_, _ = fmt.Fprintf(out, "  FAILED: %s\n", s.Error)
		}
		if len(s.Found) == 0 && len(s.Did) == 0 && s.Error == "" {
			_, _ = fmt.Fprintln(out, "  nothing to settle")
		}
	}
}
