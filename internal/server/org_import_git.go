package server

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/google/uuid"

	orgexport "github.com/hyperspike/hagane/internal/export"
	"github.com/hyperspike/hagane/internal/importer"
)

// BundleImporter is gitdb's ImportBundle: a bundle's refs applied to a repo
// being imported, as ImportFetch applies a remote's, secret scan and all.
type BundleImporter interface {
	ImportBundle(ctx context.Context, repo int64, bundle io.Reader) (importer.Fetched, error)
}

// ExportRepos is how an org import (internal/export) makes its repos in
// gitdb and brings their history. Nil when gitdb can't import bundles.
func (s *Server) ExportRepos() orgexport.Repos {
	g, ok := s.git.(importer.Git)
	b, ok2 := s.git.(BundleImporter)
	if !ok || !ok2 {
		return nil
	}
	return exportRepos{s, g, b}
}

type exportRepos struct {
	s *Server
	g importer.Git
	b BundleImporter
}

func (r exportRepos) Make(ctx context.Context, id uuid.UUID, org, name string, gid int64) (int64, error) {
	if gid == 0 {
		var err error
		if gid, err = r.g.ImportCreate(ctx, id.String(), org); err != nil {
			return 0, err
		}
	}
	return gid, r.g.ImportName(ctx, gid, GitdbName(name))
}

func (r exportRepos) Load(ctx context.Context, id uuid.UUID, gid int64, bundle io.Reader, branch string) (int64, error) {
	if _, err := r.b.ImportBundle(ctx, gid, bundle); err != nil {
		return 0, err
	}
	for {
		sc, err := r.g.ImportScan(ctx, gid)
		if err != nil {
			return 0, err
		}
		if sc.LiveTokens > 0 {
			return 0, orgexport.Fatal(fmt.Errorf("%d of gitdb's own tokens in its history still work. Revoke them, then start again", sc.LiveTokens))
		}
		if sc.Done {
			break
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(importScanWait):
		}
	}
	key := RepoKey{ID: id.String(), GitdbID: gid}
	if _, ok, err := r.s.git.Branch(ctx, key, branch); err != nil {
		return 0, err
	} else if ok {
		if err := r.s.git.SetHead(ctx, key, branch); err != nil {
			return 0, err
		}
	}
	return r.s.git.Generation(ctx, key)
}
