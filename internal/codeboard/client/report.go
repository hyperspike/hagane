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

	hagane "github.com/hyperspike/hagane/client"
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
		if err := r.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- a directory in the user's checkout, for a report meant to be committed
			return false, err
		}
	}
	var suffix [8]byte
	_, _ = rand.Read(suffix[:])
	tmp := filepath.Join(dir, "."+filepath.Base(name)+".tmp-"+hex.EncodeToString(suffix[:]))
	f, err := r.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644) // #nosec G302 -- a graph report meant to be committed with the repository, readable as its other files are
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
// repository and outside .git. HAGANE_CLIENT_REPORT=off turns it off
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

// reportOff is the developer's veto: HAGANE_CLIENT_REPORT=off.
func reportOff(getenv Getenv) bool {
	return getenv != nil && strings.EqualFold(strings.TrimSpace(getenv("HAGANE_CLIENT_REPORT")), "off")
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

// Report timing: Hagane's graph worker usually finishes a build's
// analytics within seconds; the report is fetched again while it says
// they are pending.
const (
	defaultReportPoll = 2 * time.Second
	maxReportPoll     = 15 * time.Second
)

// FetchReport asks Hagane for ref's report as Markdown, and again while
// its analytics are pending, for up to wait (0: once). It returns the
// Markdown, the commit the graph reflects, and whether analytics were
// still pending.
func FetchReport(ctx context.Context, rest *hagane.ClientWithResponses, st Settings, ref string, wait time.Duration) (md, commit string, pending bool, err error) {
	deadline := time.Now().Add(wait)
	poll := defaultReportPoll
	params := &hagane.GetGraphReportParams{Markdown: ptr(true)}
	if ref != "" {
		params.Ref = &ref
	}
	for {
		res, err := rest.GetGraphReportWithResponse(ctx, st.Owner, st.Repo, params)
		if err != nil {
			return "", "", false, err
		}
		if res.JSON200 == nil {
			return "", "", false, apiErr(res.StatusCode(), res.Body, 200)
		}
		r := res.JSON200
		md := ""
		if r.Markdown != nil {
			md = *r.Markdown
		}
		if !r.AnalyticsPending || time.Now().Add(poll).After(deadline) {
			return md, r.CommitId, r.AnalyticsPending, nil
		}
		select {
		case <-ctx.Done():
			return md, r.CommitId, r.AnalyticsPending, nil
		case <-time.After(poll):
		}
		poll = min(2*poll, maxReportPoll)
	}
}
