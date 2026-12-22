package client

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
)

// Syncer keeps one repository's code graph on the server in step with the
// local branch.
type Syncer struct {
	Repo  *Repo
	API   *API
	Store StateStore
	// Scope owns the graph on the server; RepoName names the repository
	// there.
	Scope    string
	RepoName string
	// Extractors defaults to the Go extractor.
	Extractors []extract.Extractor
	Logger     *slog.Logger
	// Guard, when set, records each successful sync for the agent hooks
	// (guard.go).
	Guard *Guard
	// Source is the developer's limits on uploading source (source.go).
	Source SourceOptions
	// NoReport (CODEBOARD_CLIENT_REPORT=off) never writes the graph
	// report, whatever the repository's .codeboard/config asks (report.go).
	NoReport bool
	// NoDecisions (CODEBOARD_CLIENT_DECISIONS=off) never imports decision
	// records, whatever the scope and repository ask (decisions.go).
	NoDecisions bool
	// NoAnalyze (CODEBOARD_CLIENT_ANALYZE=off) never analyses the code,
	// whatever the repository's .codeboard/config asks (analyze.go).
	NoAnalyze bool
	// ReportPoll and ReportWait override how often, and how long, a
	// report whose analytics are pending is fetched again (tests).
	ReportPoll, ReportWait time.Duration
	// Local, when set (CODEBOARD_CLIENT_LOCAL_GRAPH=on), is the local
	// graph index each successful sync updates (localgraph.go).
	Local *LocalGraph

	mu   sync.Mutex
	last Outcome

	reportMu     sync.Mutex
	reportCancel context.CancelFunc
	reportDone   chan struct{} // closed when the latest report write ends
	// ModCache is the Go module cache analysis reads third-party types
	// from (GoModCache); "" leaves them unknown.
	ModCache string
}

// Outcome reports one sync.
type Outcome struct {
	Time   time.Time               `json:"time"`
	Commit string                  `json:"commit,omitempty"`
	Ref    string                  `json:"ref,omitempty"`
	Action string                  `json:"action"` // up_to_date | ingested | skipped | failed
	Full   bool                    `json:"full,omitempty"`
	Reason string                  `json:"reason,omitempty"`
	Result *codegraph.IngestResult `json:"result,omitempty"`
	// SourceUploaded counts source files uploaded (scopes in full mode).
	SourceUploaded int `json:"source_uploaded,omitempty"`
	// Decisions counts decision records imported as memories
	// (decisions.go).
	Decisions *DecisionOutcome `json:"decisions,omitempty"`
	// Analysis is the client's own analysis of the commit, in
	// repositories that opt in (analyze.go).
	Analysis *AnalysisOutcome `json:"analysis,omitempty"`
}

// Last is the most recent outcome.
func (s *Syncer) Last() Outcome {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last
}

func (s *Syncer) logger() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.New(slog.DiscardHandler)
}

// Sync brings the server's graph for the current branch up to the checked
// out commit:
//
//   - nothing to do when this machine already ingested that commit with the
//     current extractor;
//   - otherwise extract the commit's tree and send the files whose
//     extraction changed since the last ingest (or everything, the first
//     time), based on the last ingested commit;
//   - on a conflict (another client moved the graph): if the server already
//     has this commit, adopt it; if the server's head is an ancestor of this
//     commit, send a full extraction on top of it; if it is unknown here or
//     diverged (a teammate's newer push), leave it alone.
//
// Detached HEADs are not synced: they would all share one "HEAD" graph.
func (s *Syncer) Sync(ctx context.Context) (Outcome, error) { return s.SyncWith(ctx, SyncOptions{}) }

// SyncOptions tunes SyncWith.
type SyncOptions struct {
	// Force re-extracts the commit and sends all of it, replacing the
	// server's graph of the commit even when this machine or another
	// client already ingested it, and asks the server again which source
	// files it lacks. It still leaves a newer or diverged graph alone.
	Force bool
}

// SyncWith is Sync with o.
func (s *Syncer) SyncWith(ctx context.Context, o SyncOptions) (out Outcome, err error) {
	var local syncedInput // the extraction, when this sync made one
	defer func() {
		out.Time = time.Now()
		if err != nil {
			out.Action, out.Reason = "failed", err.Error()
		}
		s.mu.Lock()
		s.last = out
		s.mu.Unlock()
		// The server's graph is at this commit: write its report where
		// the repository asks for one.
		if out.Action == "ingested" || out.Action == "up_to_date" {
			s.scheduleReport(ctx, out.Ref, out.Commit)
			local.head = Head{Ref: out.Ref, Commit: out.Commit}
			local.extract = func(ctx context.Context) ([]codegraph.File, fs.FS, error) { return s.extractAt(ctx, local.head) }
			s.Local.synced(ctx, local)
		}
	}()
	head, err := s.Repo.Head()
	if errors.Is(err, ErrNoCommits) {
		return Outcome{Action: "skipped", Reason: err.Error()}, nil
	}
	if err != nil {
		return Outcome{}, err
	}
	out = Outcome{Commit: head.Commit, Ref: head.Ref}
	if head.Ref == "HEAD" {
		out.Action, out.Reason = "skipped", "detached HEAD; check out a branch to sync"
		return out, nil
	}
	unlock, err := s.Store.Lock(s.API.Base, s.Scope, s.RepoName, head.Ref)
	if err != nil {
		return out, err
	}
	defer unlock()
	st, err := s.Store.Load(s.API.Base, s.Scope, s.RepoName, head.Ref)
	if err != nil {
		return out, err
	}
	if st.Head == head.Commit && st.Extractor == extract.Version && !o.Force {
		out.Action = "up_to_date"
		s.recordStatus(head, st.Files)
		return out, nil
	}

	// A watcher's repository stays open for the session; reopen it so a
	// repack since the last sync (git gc) cannot wedge every sync from now
	// on with "object not found".
	if err := s.Repo.Reopen(); err != nil {
		return out, err
	}
	start := time.Now()
	files, fsys, err := s.extractAt(ctx, head)
	if err != nil {
		return out, err
	}
	// Before hashing: attrs.blob is part of each file's extraction.
	plan := s.planSource(ctx, fsys, files, &st)
	local.files, local.fsys = files, fsys
	hashes := FileHashes(files)
	s.logger().Info("extracted", "commit", head.Commit, "files", len(files), "duration", time.Since(start).String())

	in := codegraph.IngestInput{Scope: s.Scope, Repo: s.RepoName, Ref: head.Ref, Commit: head.Commit, Extractor: extract.Version}
	switch {
	case o.Force:
		in.Full, in.Files, in.BaseCommit = true, files, st.Head
	case st.Head != "" && st.Extractor == extract.Version:
		in.BaseCommit = st.Head
		for _, f := range files {
			if st.Files[f.Path] != hashes[f.Path] {
				in.Files = append(in.Files, f)
			}
		}
		for p := range st.Files {
			if _, ok := hashes[p]; !ok {
				in.Removed = append(in.Removed, p)
			}
		}
		slices.Sort(in.Removed)
	default:
		in.Full, in.Files = true, files
	}

	save := func(commit string) error {
		if err := s.Store.Save(State{Server: s.API.Base, Scope: s.Scope, Repo: s.RepoName, Ref: head.Ref,
			Head: commit, Extractor: extract.Version, Files: hashes, Blobs: st.Blobs}); err != nil {
			return err
		}
		s.recordStatus(head, hashes)
		return nil
	}
	// Blobs first, so the graph never points at content the server has not
	// had the chance to store.
	out.SourceUploaded = s.uploadSource(ctx, plan)
	for range 3 {
		res, err := s.API.Ingest(ctx, in)
		var conflict *IngestConflict
		switch {
		case err == nil:
			out.Action, out.Full, out.Result = "ingested", in.Full, &res
			if err := save(head.Commit); err != nil {
				return out, err
			}
			if d := s.importDecisions(ctx, head, fsys, o.Force); !d.empty() {
				out.Decisions = &d
			}
			out.Analysis = s.analyzeAfterIngest(ctx, head, files)
			return out, nil
		case !errors.As(err, &conflict):
			return out, err
		}
		cur := conflict.CurrentHead
		if cur == head.Commit && conflict.CurrentExtractor == extract.Version && !o.Force {
			// Another client (another session here, or a teammate) already
			// ingested this commit with this extractor; extraction is
			// deterministic, so the server holds exactly these files. Built
			// by another extractor (or by a server that does not say), the
			// commit is its own ancestor, so the full extraction below
			// replaces it.
			out.Action, out.Reason = "up_to_date", "already ingested by another client"
			return out, save(head.Commit)
		}
		if cur == head.Commit && codegraph.ExtractorNewer(conflict.CurrentExtractor, extract.Version) {
			// A newer build ingested this commit; replacing its graph with
			// this older extractor's would be a full rewrite the newer
			// client then undoes (and the server refuses it).
			out.Action = "skipped"
			out.Reason = fmt.Sprintf("the server's graph of %s was built by %s, newer than this client's %s; "+
				"update the codeboard client", short(cur), conflict.CurrentExtractor, extract.Version)
			return out, save(head.Commit)
		}
		if cur != "" {
			known, is, err := s.Repo.IsAncestor(cur, head.Commit)
			if err != nil {
				return out, err
			}
			if !known || !is {
				out.Action = "skipped"
				out.Reason = fmt.Sprintf("the server's %s graph is at %s, which is not an ancestor of local %s "+
					"(a newer or diverged push); not overwriting it", head.Ref, short(cur), short(head.Commit))
				return out, nil
			}
		}
		s.logger().Info("graph moved on the server; sending a full extraction", "server_head", cur, "commit", head.Commit)
		in.Full, in.Files, in.Removed, in.BaseCommit = true, files, nil, cur
	}
	return out, errors.New("the server's graph kept moving; will retry on the next commit")
}

// recordStatus tells the agent hooks which commit and files the graph
// holds. A failure only costs hints, so it is logged, not returned.
func (s *Syncer) recordStatus(head Head, files map[string]string) {
	if s.Guard == nil {
		return
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	if err := s.Guard.SaveStatus(GraphStatus{Ref: head.Ref, Commit: head.Commit, SyncedAt: time.Now(), Files: paths}); err != nil {
		s.logger().Warn("record graph status for agent hooks", "err", err)
	}
}

func (s *Syncer) extractAt(ctx context.Context, head Head) ([]codegraph.File, fs.FS, error) {
	fsys, err := s.Repo.TreeFS(head.Commit)
	if err != nil {
		return nil, nil, err
	}
	xs := s.Extractors
	if len(xs) == 0 {
		xs = languages.All()
	}
	res, err := extract.Extract(ctx, extract.Options{Root: s.Repo.Root, FS: fsys}, xs...)
	if err != nil {
		return nil, nil, err
	}
	for _, w := range res.Warnings {
		s.logger().Warn("extraction", "warning", w)
	}
	return s.withHistory(ctx, head, fsys, res.Files), fsys, nil
}

// withHistory adds the files that change together (co-change.md) and the
// documents describing files (doc-history-links.md), from the history of
// head's ancestors. Without them the graph only misses hints, so a
// failure is logged, not returned.
func (s *Syncer) withHistory(ctx context.Context, head Head, fsys fs.FS, files []codegraph.File) []codegraph.File {
	start := time.Now()
	cache := s.Store.historyCache(s.API.Base, s.Scope, s.RepoName, head.Ref)
	defer func() {
		if err := cache.Save(); err != nil {
			s.logger().Warn("save history cache", "err", err)
		}
	}()
	opts := extract.Options{Root: s.Repo.Root, FS: fsys}
	commits, err := s.Repo.History(ctx, head.Commit, extract.CoChangeWindow, cache)
	if err != nil {
		s.logger().Warn("read history for change pairs", "err", err)
	} else {
		var why string
		if files, why = extract.CoChange(opts, files, commits); why != "" {
			s.logger().Info("no change pairs", "commits", len(commits), "reason", why)
		} else {
			s.logger().Info("change pairs", "commits", len(commits), "duration", time.Since(start).String())
		}
	}
	start = time.Now()
	units, err := s.Repo.Units(ctx, head.Commit, extract.CoChangeWindow, cache)
	if err != nil {
		s.logger().Warn("read history for document links", "err", err)
		return files
	}
	var why string
	if files, why = extract.DocLinks(opts, files, units); why != "" {
		s.logger().Info("no document links", "changes", len(units), "reason", why)
	} else {
		s.logger().Info("document links", "changes", len(units), "duration", time.Since(start).String())
	}
	return files
}

func short(commit string) string {
	if len(commit) > 12 {
		return commit[:12]
	}
	return commit
}
