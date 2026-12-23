package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
	"github.com/hyperspike/hagane/internal/codeboard/telemetry"
)

const graphUsage = `usage: codeboard graph worker | extract [--json] [DIR]

  worker   keep code graphs fast to traverse after ingests: refresh node
           analytics and run pgGraph maintenance. Connects as a member of
           codeboard_graph through CODEBOARD_GRAPH_DATABASE_URL
           (codeboard db create-login --role graph). CODEBOARD_GRAPH_INTERVAL
           sets the pass interval (default 5s). With the embedding settings
           serve uses (CODEBOARD_EMBEDDING_MODEL ...), it also joins
           declarations whose embeddings are close with
           semantically_similar_to edges (CODEBOARD_CODE_SIMILAR_THRESHOLD).
  extract  extract DIR's code graph locally (default .) and print a summary,
           or with --json the files as the ingest API takes them. Nothing is
           sent anywhere.`

func graphCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("missing graph command\n%s", graphUsage)
	}
	switch args[0] {
	case "worker":
		return graphWorker(ctx)
	case "extract":
		return graphExtract(ctx, args[1:])
	}
	return fmt.Errorf("unknown graph command %q\n%s", args[0], graphUsage)
}

func graphWorker(ctx context.Context) error {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	interval := 5 * time.Second
	if v := os.Getenv("CODEBOARD_GRAPH_INTERVAL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return fmt.Errorf("CODEBOARD_GRAPH_INTERVAL=%q is not a positive duration such as 5s", v)
		}
		interval = d
	}
	// graph.maintenance() rebuilds every repository's projection; fold
	// pending changes at most this often unless the backlog is large
	// (codegraph.Maintainer.MaintainAfter, docs/decisions/code-graph-schema.md).
	maintainAfter, err := envDuration("CODEBOARD_GRAPH_MAINTAIN_AFTER", 2*time.Minute)
	if err != nil {
		return err
	}
	maintainRows, err := envInt("CODEBOARD_GRAPH_MAINTAIN_ROWS", 20000)
	if err != nil {
		return err
	}
	if maintainAfter < 0 || maintainRows < 0 {
		return errors.New("CODEBOARD_GRAPH_MAINTAIN_AFTER and CODEBOARD_GRAPH_MAINTAIN_ROWS must not be negative (0 maintains after every change)")
	}
	es, err := loadEmbeddingSettings()
	if err != nil {
		return err
	}
	metrics, stopTracing, err := startTelemetry(ctx, "graph", logger)
	if err != nil {
		return err
	}
	defer stopTracing()
	return withRuntimePool(ctx, "CODEBOARD_GRAPH_DATABASE_URL", postgres.RoleGraph, telemetry.PGXTracer{Metrics: metrics}, func(pool *pgxpool.Pool) error {
		metrics.RegisterPool(pool, "graph")
		m := codegraph.NewMaintainer(pool)
		m.Logger = logger
		m.MaintainAfter, m.MaintainRows = maintainAfter, int64(maintainRows)
		metrics.RegisterGraph(m.LastPass, func(ctx context.Context) (float64, float64, error) {
			st, err := db.New(pool).CodeGraphsDueStats(ctx)
			return float64(st.Due), st.OldestSeconds, err
		})
		// Similarity edges compare the vectors graph_search uses; the
		// worker reads them and needs no provider of its own.
		if es.kind != "" && es.codeSimilar > 0 {
			m.Similarity = &codegraph.Similarity{Model: es.model.Name, Threshold: es.codeSimilar}
			logger.Info("similarity edges enabled", "model", es.model.Name, "threshold", es.codeSimilar)
		}
		started := time.Now()
		// A pass includes graph.maintenance(), which rebuilds the whole
		// graph; allow it several intervals plus slack before reporting the
		// worker as stuck.
		limit := 5*interval + 2*time.Minute
		live := func() error {
			last := m.LastPass()
			if last.IsZero() {
				last = started
			}
			if time.Since(last) > limit {
				return errors.New("no graph maintenance pass completed since " + last.UTC().Format(time.RFC3339))
			}
			return nil
		}
		serveOps(ctx, logger, metrics, live, func(ctx context.Context) error { return pool.Ping(ctx) })
		logger.Info("graph worker started", "interval", interval.String())
		return m.Run(ctx, interval)
	})
}

func graphExtract(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("graph extract", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "print the extracted files as JSON")
	_ = fs.Parse(args)
	root := "."
	if fs.NArg() > 0 {
		root = fs.Arg(0)
	}
	start := time.Now()
	opts := extract.Options{Root: root}
	// In a git checkout, files git ignores (build output, generated
	// headers) are left out, as a commit's tree leaves them out of a sync.
	repo, repoErr := client.OpenRepo(root)
	if repoErr == nil {
		ignored, err := repo.Ignored(root)
		if err != nil {
			return err
		}
		opts.Include = func(rel string) bool { return !ignored(rel) }
	}
	res, err := extract.Extract(ctx, opts, languages.All()...)
	if err != nil {
		return err
	}
	for _, w := range res.Warnings {
		fmt.Fprintln(os.Stderr, "warning:", w)
	}
	// Files that change together, and documents describing files, from
	// the history of a git checkout's HEAD (the working tree's edits are
	// not history).
	if repoErr == nil {
		if head, err := repo.Head(); err == nil {
			// Each commit's changes, kept between runs: a commit's diff
			// never changes, and the walk is most of a rerun's time.
			cache := client.OpenHistoryCache(historyCacheFile(repo.Root))
			defer func() {
				if err := cache.Save(); err != nil {
					fmt.Fprintln(os.Stderr, "warning: history cache:", err)
				}
			}()
			commits, err := repo.History(ctx, head.Commit, extract.CoChangeWindow, cache)
			if err != nil {
				fmt.Fprintln(os.Stderr, "warning: history:", err)
			} else {
				var why string
				if res.Files, why = extract.CoChange(opts, res.Files, commits); why != "" {
					fmt.Fprintln(os.Stderr, "no change pairs:", why)
				}
			}
			units, err := repo.Units(ctx, head.Commit, extract.CoChangeWindow, cache)
			if err != nil {
				fmt.Fprintln(os.Stderr, "warning: history:", err)
			} else {
				var why string
				if res.Files, why = extract.DocLinks(opts, res.Files, units); why != "" {
					fmt.Fprintln(os.Stderr, "no document links:", why)
				}
			}
		}
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{"extractor": extract.Version, "files": res.Files})
	}
	nodes, edges := map[string]int{}, map[string]int{}
	var n, e, x int
	for _, f := range res.Files {
		x += len(f.ExternalRefs)
		for _, x := range f.Nodes {
			nodes[x.Kind]++
		}
		for _, x := range f.Edges {
			edges[x.Kind]++
		}
		n, e = n+len(f.Nodes), e+len(f.Edges)
	}
	fmt.Printf("%d files, %d nodes, %d edges, %d external references in %s (%s)\n", len(res.Files), n, e, x,
		time.Since(start).Round(time.Millisecond), extract.Version)
	for _, m := range []struct {
		title  string
		counts map[string]int
	}{{"nodes", nodes}, {"edges", edges}} {
		kinds := make([]string, 0, len(m.counts))
		for k := range m.counts {
			kinds = append(kinds, k)
		}
		slices.Sort(kinds)
		fmt.Printf("%s:", m.title)
		for _, k := range kinds {
			fmt.Printf(" %s=%d", k, m.counts[k])
		}
		fmt.Println()
	}
	return nil
}

// historyCacheFile is where the history of the checkout at root is kept:
// the user's cache directory, by the checkout's path. Without one, the
// cache stays in memory (an unwritable file is a warning).
func historyCacheFile(root string) string {
	dir := os.Getenv("XDG_CACHE_HOME")
	if dir == "" {
		var err error
		if dir, err = os.UserCacheDir(); err != nil {
			return ""
		}
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		abs = root
	}
	sum := sha256.Sum256([]byte(abs))
	return filepath.Join(dir, "codeboard", "history", hex.EncodeToString(sum[:12])+".json")
}
