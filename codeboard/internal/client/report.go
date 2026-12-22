package client

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// Writing the graph report into the repository
// (docs/decisions/code-graph-report.md, "Writing GRAPH_REPORT.md"). The
// report is Markdown the server renders from extracted, untrusted source;
// it is only ever written as text.

// DefaultReportFile is where the report goes when nothing says otherwise:
// graphify's name, at the repository root.
const DefaultReportFile = "GRAPH_REPORT.md"

// reportHeading starts every report (codegraph.Report.Markdown). An
// existing file that does not start with it is not a report and is not
// overwritten without force.
const reportHeading = "# Graph report: "

// maxReportBytes bounds reading an existing file to compare it.
const maxReportBytes = 64 << 20

// ErrNotReport refuses to overwrite a file that is not a graph report.
var ErrNotReport = errors.New("not a graph report (it does not start with \"# Graph report: \"); refusing to overwrite it")

// WriteReportFile writes content to name, a path relative to root that
// must stay inside it, and reports whether the file changed:
//
//   - nothing is written when the file already holds content;
//   - the file is replaced atomically, by a temporary file in the same
//     directory renamed over it, so a reader never sees half a report;
//   - a symlink (or anything but a regular file) at name is refused, never
//     followed, and os.Root keeps every other step inside root;
//   - an existing file that is not a report is refused unless force.
//
// Missing parent directories are created.
func WriteReportFile(root, name string, content []byte, force bool) (bool, error) {
	if !filepath.IsLocal(name) {
		return false, fmt.Errorf("report path %q is outside %s", name, root)
	}
	name = filepath.Clean(name)
	r, err := os.OpenRoot(root)
	if err != nil {
		return false, err
	}
	defer func() { _ = r.Close() }()
	fi, err := r.Lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return false, err
	case fi.Mode()&fs.ModeSymlink != 0:
		return false, fmt.Errorf("%s is a symlink; refusing to write the report through it", name)
	case !fi.Mode().IsRegular():
		return false, fmt.Errorf("%s is not a regular file", name)
	default:
		old, err := readRegular(r, name, fi)
		if err != nil {
			return false, err
		}
		if bytes.Equal(old, content) {
			return false, nil
		}
		if !force && !bytes.HasPrefix(old, []byte(reportHeading)) {
			return false, fmt.Errorf("%s: %w", name, ErrNotReport)
		}
	}
	dir := filepath.Dir(name)
	if dir != "." {
		if err := r.MkdirAll(dir, 0o755); err != nil {
			return false, err
		}
	}
	var suffix [8]byte
	_, _ = rand.Read(suffix[:])
	tmp := filepath.Join(dir, "."+filepath.Base(name)+".tmp-"+hex.EncodeToString(suffix[:]))
	f, err := r.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return false, err
	}
	_, err = f.Write(content)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = r.Rename(tmp, name)
	}
	if err != nil {
		_ = r.Remove(tmp)
		return false, err
	}
	return true, nil
}

// readRegular reads name, checking that what it opened is the regular file
// Lstat saw (not a symlink swapped in since).
func readRegular(r *os.Root, name string, want fs.FileInfo) ([]byte, error) {
	f, err := r.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	got, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(want, got) {
		return nil, fmt.Errorf("%s changed while being read", name)
	}
	return io.ReadAll(io.LimitReader(f, maxReportBytes))
}

// ReportFileFor is where syncs of the repository at root write the report:
// "" (the default) for nowhere. It is opted into per repository with
// "report = on" (DefaultReportFile) or "report = PATH" in .codeboard/config,
// PATH being a relative, slash-separated path to a .md file inside the
// repository and outside .git. CODEBOARD_CLIENT_REPORT=off turns it off
// whatever the repository says. An unusable setting is an error, and no
// report is written.
func ReportFileFor(root string, getenv Getenv) (string, error) {
	if reportOff(getenv) {
		return "", nil
	}
	v, ok := repoConfigValue(root, "report")
	if !ok {
		return "", nil
	}
	switch strings.ToLower(v) {
	case "", "off", "false", "no":
		return "", nil
	case "on", "true", "yes":
		return DefaultReportFile, nil
	}
	name, err := ValidReportPath(v)
	if err != nil {
		return "", fmt.Errorf(".codeboard/config: report = %w", err)
	}
	return name, nil
}

// reportOff is the developer's veto: CODEBOARD_CLIENT_REPORT=off.
func reportOff(getenv Getenv) bool {
	return getenv != nil && strings.EqualFold(strings.TrimSpace(getenv("CODEBOARD_CLIENT_REPORT")), "off")
}

// ValidReportPath checks a report path given relative to the repository
// root: slash-separated, inside the repository, outside .git, naming a .md
// file. It returns the path in the platform's form.
func ValidReportPath(v string) (string, error) {
	p := path.Clean(v)
	if strings.Contains(v, `\`) || !filepath.IsLocal(filepath.FromSlash(p)) {
		return "", fmt.Errorf("%q must be a relative path inside the repository", v)
	}
	if !strings.EqualFold(path.Ext(p), ".md") {
		return "", fmt.Errorf("%q must name a .md file", v)
	}
	for _, part := range strings.Split(p, "/") {
		if strings.EqualFold(part, ".git") {
			return "", fmt.Errorf("%q must be outside .git", v)
		}
	}
	return filepath.FromSlash(p), nil
}

// repoConfigValue is key's last value in the repository's
// .codeboard/config ("key = value" lines; # starts a comment line), read
// inside root only.
func repoConfigValue(root, key string) (string, bool) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return "", false
	}
	defer func() { _ = r.Close() }()
	f, err := r.Open(".codeboard/config")
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	var val string
	var found bool
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if ok && strings.TrimSpace(k) == key {
			val, found = strings.TrimSpace(v), true
		}
	}
	return val, found
}

// Report timing after a sync: the graph worker usually processes an ingest
// within seconds, so the report is fetched at once, written, and fetched
// again while the server says its analytics are pending.
const (
	defaultReportPoll = 2 * time.Second
	defaultReportWait = 2 * time.Minute
	maxReportPoll     = 15 * time.Second
)

// scheduleReport writes the report of commit on ref in the background,
// when the repository opted in. A newer sync cancels an older one's
// report.
func (s *Syncer) scheduleReport(ctx context.Context, ref, commit string) {
	if s.NoReport {
		return
	}
	name, err := ReportFileFor(s.Repo.Root, nil)
	if err != nil {
		s.logger().Warn("graph report not written", "err", err)
		return
	}
	if name == "" {
		return
	}
	wait := s.ReportWait
	if wait <= 0 {
		wait = defaultReportWait
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), wait)
	done := make(chan struct{})
	s.reportMu.Lock()
	if s.reportCancel != nil {
		s.reportCancel()
	}
	prev := s.reportDone
	s.reportCancel, s.reportDone = cancel, done
	s.reportMu.Unlock()
	go func() {
		defer close(done)
		defer cancel()
		// One writer at a time: the cancelled one finishes first.
		if prev != nil {
			<-prev
		}
		s.writeReport(rctx, name, ref, commit)
	}()
}

// WaitReport waits until the report the latest sync started has been
// written for good (analytics included, or given up on), or ctx ends.
func (s *Syncer) WaitReport(ctx context.Context) {
	s.reportMu.Lock()
	done := s.reportDone
	s.reportMu.Unlock()
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// FetchReport asks for ref's report, and again while its analytics are
// pending, for up to wait (0: once).
func (s *Syncer) FetchReport(ctx context.Context, ref string, wait time.Duration) (GraphReport, error) {
	deadline := time.Now().Add(wait)
	poll := s.ReportPoll
	if poll <= 0 {
		poll = defaultReportPoll
	}
	for {
		rep, err := s.API.Report(ctx, s.Scope, s.RepoName, ref)
		if err != nil || !rep.AnalyticsPending || time.Now().Add(poll).After(deadline) {
			return rep, err
		}
		select {
		case <-ctx.Done():
			return rep, nil
		case <-time.After(poll):
		}
		poll = min(2*poll, maxReportPoll)
	}
}

// ReportNow is what WriteReportNow did.
type ReportNow struct {
	Ref    string `json:"ref,omitempty"`
	Commit string `json:"commit,omitempty"`
	// File is the report's path relative to the repository root.
	File string `json:"file"`
	// Written is false when the file already held this report, or when
	// Skipped says why nothing was written.
	Written          bool   `json:"written"`
	AnalyticsPending bool   `json:"analytics_pending,omitempty"`
	Skipped          string `json:"skipped,omitempty"`
}

// WriteReportNow syncs the checked-out commit, then writes its graph
// report into the repository (the codeboard_report tool): to file, a path
// relative to the root as ValidReportPath allows, or else to the
// repository's report path (.codeboard/config) or DefaultReportFile. It
// waits up to wait for pending analytics. Unlike a sync's report it needs
// no opt-in, since someone asked for it, but it keeps WriteReportFile's
// rules and never overwrites a file that is not a graph report.
func (s *Syncer) WriteReportNow(ctx context.Context, file string, wait time.Duration) (ReportNow, error) {
	var name string
	var err error
	if file != "" {
		name, err = ValidReportPath(file)
	} else if name, err = ReportFileFor(s.Repo.Root, nil); err == nil && name == "" {
		name = DefaultReportFile
	}
	if err != nil {
		return ReportNow{}, err
	}
	res := ReportNow{File: filepath.ToSlash(name)}
	out, err := s.Sync(ctx)
	if err != nil {
		return res, err
	}
	res.Ref, res.Commit = out.Ref, out.Commit
	switch out.Action {
	case "ingested", "up_to_date":
	default:
		res.Skipped = "the sync did not reach the server: " + out.Reason
		return res, nil
	}
	rep, err := s.FetchReport(ctx, out.Ref, wait)
	if err != nil {
		return res, err
	}
	res.AnalyticsPending = rep.AnalyticsPending
	if rep.HeadCommit != out.Commit {
		res.Skipped = fmt.Sprintf("the server's %s graph is at %.12s, not the synced %.12s", out.Ref, rep.HeadCommit, out.Commit)
		return res, nil
	}
	if res.Written, err = WriteReportFile(s.Repo.Root, name, []byte(rep.Markdown), false); err != nil {
		return res, err
	}
	return res, nil
}

// writeReport fetches and writes the report until it no longer says
// analytics are pending, or ctx ends. It writes only a report of commit:
// once the server's graph has moved on, a later sync writes its own.
func (s *Syncer) writeReport(ctx context.Context, name, ref, commit string) {
	poll := s.ReportPoll
	if poll <= 0 {
		poll = defaultReportPoll
	}
	for {
		rep, err := s.API.Report(ctx, s.Scope, s.RepoName, ref)
		if err != nil {
			if ctx.Err() == nil {
				s.logger().Warn("graph report unavailable", "err", err)
			}
			return
		}
		if rep.HeadCommit != commit {
			s.logger().Info("graph report not written: the graph moved on", "commit", short(commit), "graph", short(rep.HeadCommit))
			return
		}
		changed, err := WriteReportFile(s.Repo.Root, name, []byte(rep.Markdown), false)
		if err != nil {
			s.logger().Warn("graph report not written", "path", name, "err", err)
			return
		}
		if changed {
			s.logger().Info("graph report written", "path", name, "commit", short(commit), "analytics_pending", rep.AnalyticsPending)
		}
		if !rep.AnalyticsPending {
			return
		}
		select {
		case <-ctx.Done():
			s.logger().Info("graph report left with analytics pending", "path", name, "commit", short(commit))
			return
		case <-time.After(poll):
		}
		poll = min(2*poll, maxReportPoll)
	}
}
