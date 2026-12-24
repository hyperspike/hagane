package graphsvc

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"slices"
	"strings"
	"testing/fstest"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/analyze"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
	"github.com/hyperspike/hagane/internal/codeboard/findings"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/tracing"
)

var _ server.GraphBuilder = (*Service)(nil)

// Limits on the trees the builder reads into memory: larger files are
// left out of the graph (the extractors skip far smaller ones), and a tree
// over MaxTreeBytes isn't built.
const (
	maxBuildFile = 4 << 20
	MaxTreeBytes = 512 << 20
)

// ErrTreeTooLarge is a tree over MaxTreeBytes.
var ErrTreeTooLarge = errors.New("graph: the tree is too large to build")

// builder is who writes repo's graph: the builder itself, with write (and
// for drops admin) on that repo alone.
func builder(r server.GraphRepo, admin bool) (access.Caller, uuid.UUID, error) {
	repo, err := uuid.Parse(r.ID)
	if err != nil {
		return access.Caller{}, uuid.Nil, fmt.Errorf("graph: repo id %q: %w", r.ID, err)
	}
	c := access.Caller{ID: repo, Kind: "service", DisplayName: "graph builder",
		Grants: access.Grants{WriteRepos: []uuid.UUID{repo}}}
	if admin {
		c.Grants.AdminRepos = []uuid.UUID{repo}
	}
	if org, err := uuid.Parse(r.OrgID); err == nil {
		c.Grants.ReadOrgs = []uuid.UUID{org}
	}
	return c, repo, nil
}

// Build brings the branch's graph to the commit's tree, read from gitdb.
// A graph at the commit already, from this extractor, is left alone.
//
// Every build extracts the whole tree, because references resolve across
// files. When the graph is at the extraction the builder stored with it
// last (codegraph.Extraction), the ingest is incremental: only the files
// whose extraction changed, and the paths that went. Otherwise, or when
// most files changed, it's full.
func (s *Service) Build(ctx context.Context, b server.GraphBuild) (server.GraphBuilt, error) {
	ctx, span := tracing.Tracer.Start(ctx, "graph build", trace.WithAttributes(
		attribute.String("hagane.repo_id", b.Repo.ID), attribute.String("hagane.branch", b.Branch)))
	defer span.End()
	out, err := s.build(ctx, b)
	if err != nil {
		tracing.Failed(ctx, err)
	}
	span.SetAttributes(attribute.Bool("hagane.graph.skipped", out.Skipped), attribute.Int("hagane.graph.files", out.Files))
	return out, err
}

func (s *Service) build(ctx context.Context, b server.GraphBuild) (server.GraphBuilt, error) {
	c, repo, err := builder(b.Repo, false)
	if err != nil {
		return server.GraphBuilt{}, err
	}
	org, err := uuid.Parse(b.Repo.OrgID)
	if err != nil {
		return server.GraphBuilt{}, fmt.Errorf("graph: org id %q: %w", b.Repo.OrgID, err)
	}
	moved, err := s.moved(ctx, c, repo, org, b.Branch)
	if err != nil {
		return server.GraphBuilt{}, err
	}
	head, cur, err := s.head(ctx, c, repo, b.Branch)
	if err != nil {
		return server.GraphBuilt{}, err
	}
	if head == b.Commit && cur == extract.Version {
		// A graph from before its text was indexed gets its text now.
		if err := s.textAt(ctx, c, repo, b); err != nil {
			return server.GraphBuilt{}, err
		}
		return server.GraphBuilt{Skipped: true}, nil
	}
	start := time.Now()
	fsys, err := s.tree(ctx, b.Repo.RepoKey, b.Commit)
	if err != nil {
		return server.GraphBuilt{}, err
	}
	opts := extract.Options{Root: "/" + b.Name, FS: fsys}
	res, err := extract.Extract(ctx, opts, languages.All()...)
	if err != nil {
		return server.GraphBuilt{}, fmt.Errorf("graph: extract: %w", err)
	}
	res.Files = s.fromHistory(ctx, b, opts, res.Files)
	// The planning file is the builder's alone; on the default branch it
	// is written with the code, placed in the declarations just extracted.
	res.Files = codegraph.PlanningApart(res.Files)
	if b.Planning != nil {
		loc, have := filesLocator(res.Files)
		res.Files = append(res.Files, planningFile(b.Planning, s.resolved(ctx, b.Repo.RepoKey, b.Planning), loc, have))
	}
	extracted := time.Now()
	hashes := codegraph.FileHashes(res.Files)
	full := codegraph.IngestInput{RepoID: repo, OrgID: org, Repo: b.Name, Ref: b.Branch, Commit: b.Commit,
		BaseCommit: head, Full: true, Extractor: extract.Version, Files: res.Files}
	in := full
	if head != "" && cur == extract.Version {
		last, ok, err := s.graph.LastExtraction(ctx, c, repo, b.Branch)
		if err != nil {
			return server.GraphBuilt{}, err
		}
		if ok && last.Commit == head && last.Extractor == extract.Version {
			in = incremental(full, last.Files, hashes)
		}
	}
	_, err = s.graph.Ingest(ctx, c, in)
	// The builder is the graph's only writer, so a head it didn't expect
	// (a build that raced it, or a graph from before the builder) is one
	// to replace, in full.
	if ce := (*codegraph.ConflictError)(nil); errors.As(err, &ce) && (ce.CurrentHead != head || !in.Full) {
		in = full
		in.BaseCommit = ce.CurrentHead
		_, err = s.graph.Ingest(ctx, c, in)
	}
	if err != nil {
		return server.GraphBuilt{}, fmt.Errorf("graph: ingest: %w", err)
	}
	// The text code search reads, of the same tree: after the graph, so
	// text never runs ahead of it.
	if _, err := s.graph.IndexText(ctx, c, repo, b.Branch, b.Commit, fsys); err != nil {
		return server.GraphBuilt{}, fmt.Errorf("graph: %w", err)
	}
	// Without it, the next build is full: no harm but time.
	if err := s.graph.SaveExtraction(ctx, c, repo, b.Branch, codegraph.Extraction{Commit: b.Commit,
		Extractor: extract.Version, Files: hashes}); err != nil {
		slog.WarnContext(ctx, "graph: store the extraction", "repo", b.Repo.ID, "branch", b.Branch, "err", err)
	}
	analysed := time.Now()
	found := s.analyse(ctx, c, repo, b, opts, res.Files)
	out := server.GraphBuilt{Files: len(res.Files), Warnings: len(res.Warnings), Moved: moved, Full: in.Full,
		Ingested: len(in.Files) + len(in.Removed)}
	for _, f := range res.Files {
		out.Nodes += len(f.Nodes)
	}
	attrs := []any{"repo", b.Repo.ID, "branch", b.Branch, "commit", b.Commit, "files", out.Files,
		"nodes", out.Nodes, "warnings", out.Warnings, "full", in.Full, "ingested", out.Ingested,
		"extract", extracted.Sub(start).Round(time.Millisecond).String()}
	if found >= 0 {
		attrs = append(attrs, "findings", found, "analyse", time.Since(analysed).Round(time.Millisecond).String())
	}
	slog.InfoContext(ctx, "graph: built", append(attrs, "took", time.Since(start).Round(time.Millisecond).String())...)
	return out, nil
}

// Above this share of the tree's files changed, an ingest is full: it
// writes about as much, and leaves nothing of the old graph to doubt.
const maxIncrementalShare = 0.5

// incremental is full as an incremental ingest on top of the extraction
// whose file hashes are last: the files whose extraction changed, and the
// paths gone. Too many changes keep it full.
func incremental(full codegraph.IngestInput, last, now map[string]string) codegraph.IngestInput {
	in := full
	in.Full, in.Files = false, nil
	for _, f := range full.Files {
		// The planning file is rewritten between builds, so the hash
		// stored with the last build may not be what the graph holds.
		if last[f.Path] != now[f.Path] || f.Path == codegraph.PlanningPath {
			in.Files = append(in.Files, f)
		}
	}
	for p := range last {
		if _, ok := now[p]; !ok {
			in.Removed = append(in.Removed, p)
		}
	}
	slices.Sort(in.Removed)
	if float64(len(in.Files)+len(in.Removed)) > maxIncrementalShare*float64(max(len(full.Files), 1)) {
		return full
	}
	return in
}

// DropBranch empties the branch's graph, if it has one.
func (s *Service) DropBranch(ctx context.Context, r server.GraphRepo, branch string) error {
	c, repo, err := builder(r, true)
	if err != nil {
		return err
	}
	if _, err := s.graph.DropGraphs(ctx, c, repo, branch); err != nil && !errors.Is(err, access.ErrNotFound) {
		return err
	}
	return s.graph.DropText(ctx, c, repo, branch)
}

// textAt indexes the branch's text at b.Commit, unless it is already.
func (s *Service) textAt(ctx context.Context, c access.Caller, repo uuid.UUID, b server.GraphBuild) error {
	have, err := s.graph.TextRefs(ctx, c, []codegraph.TextRef{{RepoID: repo, Ref: b.Branch}})
	if err != nil {
		return fmt.Errorf("graph: text: %w", err)
	}
	if len(have) == 1 && have[0].Commit == b.Commit {
		return nil
	}
	fsys, err := s.tree(ctx, b.Repo.RepoKey, b.Commit)
	if err != nil {
		return err
	}
	if _, err := s.graph.IndexText(ctx, c, repo, b.Branch, b.Commit, fsys); err != nil {
		return fmt.Errorf("graph: %w", err)
	}
	return nil
}

// moved purges repo's graphs when the graph database holds them in an org
// other than org: Hagane has moved the repo (a transfer), and a graph's
// rows are its repo's org's (§1.3). It returns the other branches whose
// graphs it purged, for the server to rebuild.
func (s *Service) moved(ctx context.Context, c access.Caller, repo, org uuid.UUID, branch string) ([]string, error) {
	had, ok, err := s.graph.RepoOrg(ctx, c, repo)
	if err != nil || !ok || had == org {
		return nil, err
	}
	gs, err := s.graph.ListGraphs(ctx, c, repo)
	if err != nil && !errors.Is(err, codegraph.ErrNoGraph) && !errors.Is(err, access.ErrNotFound) {
		return nil, err
	}
	var others []string
	for _, g := range gs {
		if g.Dependency == "" && g.Ref != branch {
			others = append(others, g.Ref)
		}
	}
	if _, err := s.graph.PurgeRepo(ctx, purger(repo, uuid.Nil), repo); err != nil {
		return nil, fmt.Errorf("graph: purge the moved repo: %w", err)
	}
	slog.Info("graph: repo moved to another org; its graphs are rebuilt there", "repo", repo, "from", had, "to", org,
		"branches", len(others)+1)
	return others, nil
}

// head is the branch graph's commit and extractor, "" for none.
func (s *Service) head(ctx context.Context, c access.Caller, repo uuid.UUID, branch string) (commit, extractor string, err error) {
	gs, err := s.graph.ListGraphs(ctx, c, repo)
	if err != nil && !errors.Is(err, codegraph.ErrNoGraph) && !errors.Is(err, access.ErrNotFound) {
		return "", "", err
	}
	for _, g := range gs {
		if g.Ref == branch && g.Dependency == "" {
			return g.HeadCommit, g.Extractor, nil
		}
	}
	return "", "", nil
}

// tree reads the commit's tree from gitdb's archive into memory.
func (s *Service) tree(ctx context.Context, repo server.RepoKey, commit string) (fstest.MapFS, error) {
	rc, _, err := s.git.Archive(server.AsService(ctx), repo, commit)
	if err != nil {
		return nil, fmt.Errorf("graph: archive: %w", err)
	}
	defer func() { _ = rc.Close() }()
	return readTar(rc, MaxTreeBytes)
}

// readTar is the regular files of a tar archive, by clean relative path.
// Links, files over maxBuildFile and paths leaving the root are left out.
func readTar(r io.Reader, limit int64) (fstest.MapFS, error) {
	fsys := fstest.MapFS{}
	tr := tar.NewReader(r)
	var total int64
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return fsys, nil
		}
		if err != nil {
			return nil, fmt.Errorf("graph: archive: %w", err)
		}
		if h.Typeflag != tar.TypeReg || h.Size > maxBuildFile {
			continue
		}
		name := path.Clean(strings.TrimPrefix(h.Name, "./"))
		if name == "." || path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
			continue
		}
		if total += h.Size; total > limit {
			return nil, ErrTreeTooLarge
		}
		data, err := io.ReadAll(io.LimitReader(tr, h.Size))
		if err != nil {
			return nil, fmt.Errorf("graph: archive: %w", err)
		}
		fsys[name] = &fstest.MapFile{Data: data, Mode: 0o644, ModTime: h.ModTime}
	}
}

// fromHistory adds what the branch's history says to files, as the client
// did from a checkout (docs/codeboard/decisions/co-change.md,
// doc-history-links.md): the files that change together, from the last
// extract.CoChangeWindow commits but merges, and the documents that
// describe files, from as many first-parent commits, each merge the whole
// change it brought. Without history the graph is built without them.
func (s *Service) fromHistory(ctx context.Context, b server.GraphBuild, opts extract.Options, files []codegraph.File) []codegraph.File {
	for _, h := range []struct {
		firstParent bool
		add         func(extract.Options, []codegraph.File, []extract.Commit) ([]codegraph.File, string)
	}{{false, extract.CoChange}, {true, extract.DocLinks}} {
		hist, err := s.git.History(ctx, b.Repo.RepoKey, b.Commit, extract.CoChangeWindow, h.firstParent)
		if err != nil {
			slog.Warn("graph: history", "repo", b.Repo.ID, "branch", b.Branch, "err", err)
			continue
		}
		files, _ = h.add(opts, files, namedAtHead(hist))
	}
	return files
}

// namedAtHead is hist (newest first) with each path named as at its first
// commit: older commits name a renamed file by its old name.
func namedAtHead(hist []server.HistoryCommit) []extract.Commit {
	alias := map[string]string{} // older name -> name at the head
	current := func(p string) string {
		if q, ok := alias[p]; ok {
			return q
		}
		return p
	}
	out := make([]extract.Commit, 0, len(hist))
	for _, c := range hist {
		ec := extract.Commit{Hash: c.ID, Paths: make([]string, 0, len(c.Changes))}
		for _, ch := range c.Changes {
			p := current(ch.Path)
			ec.Paths = append(ec.Paths, p)
			if ch.Added {
				ec.Added = append(ec.Added, p)
			}
		}
		for _, ch := range c.Changes {
			if ch.From != "" {
				alias[ch.From] = current(ch.Path)
			}
		}
		out = append(out, ec)
	}
	return out
}

// analysisTimeout bounds one build's analysis: past it the build keeps
// its graph and the branch its earlier findings.
const analysisTimeout = 5 * time.Minute

// analyse runs the analysers on the build's tree, with the files it
// extracted for the graph rules, and stores what they found for the
// branch at the commit, replacing each tool's earlier findings. It
// returns how many findings it stored (-1 when it didn't run). A failure
// is logged, never the build's: the graph stands without findings.
func (s *Service) analyse(ctx context.Context, c access.Caller, repo uuid.UUID, b server.GraphBuild, opts extract.Options, files []codegraph.File) int {
	if !s.Analysis || s.findings == nil {
		return -1
	}
	ctx, cancel := context.WithTimeout(ctx, analysisTimeout)
	defer cancel()
	ctx, span := tracing.Tracer.Start(ctx, "graph analysis")
	defer span.End()
	res, err := analyze.All(ctx, opts, analyze.Options{Files: files})
	if err != nil {
		slog.WarnContext(ctx, "graph: analyse", "repo", b.Repo.ID, "branch", b.Branch, "commit", b.Commit, "err", err)
		return -1
	}
	up, err := s.findings.Upload(ctx, c, findings.UploadInput{RepoID: repo, Ref: b.Branch, Commit: b.Commit, Runs: res.Runs})
	if err != nil {
		slog.WarnContext(ctx, "graph: store findings", "repo", b.Repo.ID, "branch", b.Branch, "commit", b.Commit, "err", err)
		return -1
	}
	n := 0
	for _, t := range up.Tools {
		n += int(t.Stored)
	}
	return n
}
