package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/reports"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Limits on a check run's reports (docs/design/check-runs.md, 7-10).
const (
	maxReportBytes   = 10 << 20
	maxReportsPerRun = 20
	// The files of a pull request's diff looked at for its coverage.
	maxCoverageFiles = 3000
	coverageBatch    = 1000
)

func (s *Server) UploadCheckRunReport(ctx context.Context, req api.UploadCheckRunReportRequestObject) (api.UploadCheckRunReportResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	run, err := q(ctx).GetCheckRun(ctx, db.GetCheckRunParams{ID: req.CheckRunId, RepoID: sc.rid})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, notFound()
	} else if err != nil {
		return nil, internalError(err)
	}
	actor, _ := sc.actor()
	if run.JobID != nil || run.CreatorID == nil || actor == nil || *run.CreatorID != *actor {
		return nil, problem(http.StatusForbidden, "not_yours", "Only the check run's creator may upload its reports; an Actions job's has none.")
	}
	b, err := io.ReadAll(io.LimitReader(req.Body, maxReportBytes+1))
	switch {
	case err != nil:
		return nil, problem(http.StatusBadRequest, "invalid_request", "The report didn't arrive whole.")
	case len(b) == 0:
		return nil, problem(http.StatusBadRequest, "empty_file", "The report is empty.")
	case len(b) > maxReportBytes:
		return nil, problem(http.StatusBadRequest, "file_too_large", "The report is over "+strconv.Itoa(maxReportBytes>>20)+" MiB.")
	}
	n, err := q(ctx).CountCheckReports(ctx, run.ID)
	if err != nil {
		return nil, internalError(err)
	}
	if n >= maxReportsPerRun {
		return nil, problem(http.StatusConflict, "too_many", "The check run has "+strconv.Itoa(maxReportsPerRun)+" reports already.")
	}
	format := string(req.Params.Format)
	p := db.CreateCheckReportParams{CheckRunID: run.ID, RepoID: sc.rid, Format: format, CreatedAt: time.Now()}
	var (
		failures []reports.Failure
		cov      *reports.Coverage
	)
	bad := problem(http.StatusBadRequest, "bad_report", "The file isn't a "+format+" report.")
	if format == reports.JUnit {
		t, err := reports.ParseJUnit(b)
		if err != nil {
			return nil, bad
		}
		p.TestsTotal, p.TestsFailed, p.TestsErrored, p.TestsSkipped = int32(t.Total), int32(t.Failed), int32(t.Errored), int32(t.Skipped) // #nosec G115 -- the counts are of test cases in a report of at most 10 MiB
		p.TestsSeconds, p.Truncated, failures = t.Time, t.MoreFailures, t.Failures
	} else {
		if cov, err = reports.Parse(format, b); err != nil {
			return nil, bad
		}
		// A Go profile's block spans many lines, so a report could name more
		// than an int32 holds (in theory; memory runs out first).
		c, l := cov.Totals()
		c, l = min(c, math.MaxInt32), min(l, math.MaxInt32)
		p.LinesCovered, p.LinesTotal, p.Truncated = int32(c), int32(l), cov.MoreFiles // #nosec G115 -- c and l are clamped to MaxInt32 above
	}
	// Failures within the run's annotations.
	if len(failures) > 0 {
		counts, err := q(ctx).CountCheckAnnotations(ctx, []uuid.UUID{run.ID})
		if err != nil {
			return nil, internalError(err)
		}
		room := maxCheckAnnotations
		for _, c := range counts {
			room -= int(c.N)
		}
		if room < len(failures) {
			failures, p.Truncated = failures[:max(room, 0)], true
		}
	}
	row, err := q(ctx).CreateCheckReport(ctx, p)
	if err != nil {
		return nil, internalError(err)
	}
	for _, f := range failures {
		if err := q(ctx).AddCheckAnnotation(ctx, failureAnnotation(run.ID, sc.rid, f)); err != nil {
			return nil, internalError(err)
		}
	}
	if cov != nil {
		if err := addCoverage(ctx, row.ID, sc.rid, cov); err != nil {
			return nil, internalError(err)
		}
	}
	return api.UploadCheckRunReport201JSONResponse(reportAPI(row)), nil
}

func failureAnnotation(run, rid uuid.UUID, f reports.Failure) db.AddCheckAnnotationParams {
	msg := f.Message
	if msg == "" {
		msg = map[bool]string{false: "Failed.", true: "Errored."}[f.Error]
	}
	a := db.AddCheckAnnotationParams{CheckRunID: run, RepoID: rid, Level: "failure", Title: cutBytes(f.Name, 255),
		Message: cutBytes(msg, 65535), RawDetails: cutBytes(f.Details, 65535)}
	if f.File != "" && len(f.File) <= 1024 {
		a.Path = f.File
		if f.Line > 0 && f.Line <= math.MaxInt32 {
			a.StartLine, a.EndLine = int32(f.Line), int32(f.Line)
		}
	}
	return a
}

func addCoverage(ctx context.Context, report, rid uuid.UUID, c *reports.Coverage) error {
	type file struct {
		Path    string  `json:"path"`
		Covered []int32 `json:"covered"`
		Missed  []int32 `json:"missed"`
	}
	var batch []file
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		js, err := json.Marshal(batch)
		if err != nil {
			return err
		}
		batch = batch[:0]
		return q(ctx).AddCheckCoverage(ctx, db.AddCheckCoverageParams{ReportID: report, RepoID: rid, Files: js})
	}
	for path, f := range c.Files {
		if len(path) > 4096 {
			continue
		}
		batch = append(batch, file{path, lines32(f.Covered), lines32(f.Missed)})
		if len(batch) == coverageBatch {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	return flush()
}

func lines32(s []int32) []int32 {
	if s == nil {
		return []int32{}
	}
	return s
}

func reportAPI(r db.CheckRunReport) api.CheckReport {
	out := api.CheckReport{Id: r.ID, Format: api.CheckReportFormat(r.Format), Truncated: r.Truncated, CreatedAt: r.CreatedAt}
	if r.Format == reports.JUnit {
		out.Tests = api.TestCounts{Total: int(r.TestsTotal), Failed: int(r.TestsFailed), Errored: int(r.TestsErrored),
			Skipped: int(r.TestsSkipped), Seconds: r.TestsSeconds}
	} else {
		out.Coverage = api.LineCoverage{Covered: int(r.LinesCovered), Lines: int(r.LinesTotal)}
	}
	return out
}

func (s *Server) ListCheckRunReports(ctx context.Context, req api.ListCheckRunReportsRequestObject) (api.ListCheckRunReportsResponseObject, error) {
	sc := s.issueScope(ctx)
	if _, err := q(ctx).GetCheckRun(ctx, db.GetCheckRunParams{ID: req.CheckRunId, RepoID: sc.rid}); errors.Is(err, pgx.ErrNoRows) {
		return nil, notFound()
	} else if err != nil {
		return nil, internalError(err)
	}
	if err := s.checkHidden(ctx, req.CheckRunId); err != nil {
		return nil, err
	}
	rows, err := q(ctx).ListCheckReports(ctx, req.CheckRunId)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.CheckReportList{Items: []api.CheckReport{}}
	for _, r := range rows {
		out.Items = append(out.Items, reportAPI(r))
	}
	return api.ListCheckRunReports200JSONResponse(out), nil
}

// lineSet is a file's lines as the reports at a commit have them: covered
// if any covered it.
type lineSet struct{ covered, missed map[int32]bool }

func (s *Server) GetPullCoverage(ctx context.Context, req api.GetPullCoverageRequestObject) (api.GetPullCoverageResponseObject, error) {
	sc := s.issueScope(ctx)
	pull, err := s.reread(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	head := pull.Head.Sha
	if head == "" {
		head = pull.MergeCommitSha
	}
	out := api.PullCoverage{Sha: head, Files: []api.FileCoverage{}}
	if head == "" {
		return api.GetPullCoverage200JSONResponse(out), nil
	}
	rows, err := q(ctx).CommitCoverage(ctx, db.CommitCoverageParams{RepoID: sc.rid, HeadSha: head})
	if err != nil {
		return nil, internalError(err)
	}
	if len(rows) == 0 {
		return api.GetPullCoverage200JSONResponse(out), nil
	}
	out.Reported = true
	files := map[string]*lineSet{}
	for _, r := range rows {
		f := files[r.Path]
		if f == nil {
			f = &lineSet{map[int32]bool{}, map[int32]bool{}}
			files[r.Path] = f
		}
		for _, l := range r.Covered {
			f.covered[l] = true
			delete(f.missed, l)
		}
		for _, l := range r.Missed {
			if !f.covered[l] {
				f.missed[l] = true
			}
		}
	}
	paths := make([]string, 0, len(files))
	for p, f := range files {
		paths = append(paths, p)
		out.Head.Covered += len(f.covered)
		out.Head.Lines += len(f.covered) + len(f.missed)
	}
	if pull.MergeBaseSha == "" {
		return api.GetPullCoverage200JSONResponse(out), nil
	}
	for offset := 0; offset < maxCoverageFiles; {
		diffs, total, _, err := s.git.CompareFiles(ctx, sc.repo.key(), pull.MergeBaseSha, head, offset, 100)
		if err != nil {
			return nil, gitError(err)
		}
		for _, d := range diffs {
			if d.Binary || d.PatchTruncated || d.Status == api.FileDiffStatusDeleted {
				continue
			}
			p, ok := reports.Match(paths, d.Path)
			if !ok {
				continue
			}
			f := files[p]
			fc := api.FileCoverage{Path: d.Path, UncoveredLines: []int{}}
			for _, l := range addedLines(d.Patch) {
				switch {
				case f.covered[l]:
					fc.Changed.Covered++
					fc.Changed.Lines++
				case f.missed[l]:
					fc.Changed.Lines++
					fc.UncoveredLines = append(fc.UncoveredLines, int(l))
				}
			}
			if fc.Changed.Lines > 0 {
				out.Files = append(out.Files, fc)
				out.Changed.Covered += fc.Changed.Covered
				out.Changed.Lines += fc.Changed.Lines
			}
		}
		offset += len(diffs)
		if len(diffs) == 0 || offset >= total {
			break
		}
	}
	slices.SortFunc(out.Files, func(a, b api.FileCoverage) int { return strings.Compare(a.Path, b.Path) })
	return api.GetPullCoverage200JSONResponse(out), nil
}

// addedLines are the head's lines a patch adds, from its hunks.
func addedLines(patch string) []int32 {
	var out []int32
	n := int32(0)
	for _, line := range strings.Split(patch, "\n") {
		switch {
		case strings.HasPrefix(line, "@@"):
			// @@ -a,b +c,d @@
			i := strings.Index(line, " +")
			if i < 0 {
				n = 0
				continue
			}
			rest := line[i+2:]
			if j := strings.IndexAny(rest, ", "); j >= 0 {
				rest = rest[:j]
			}
			v, _ := strconv.ParseInt(rest, 10, 32)
			n = int32(v)
		case n == 0:
		case strings.HasPrefix(line, "+"):
			out = append(out, n)
			n++
		case strings.HasPrefix(line, "-"), strings.HasPrefix(line, `\`):
		default:
			n++
		}
	}
	return out
}

// cutBytes cuts s to at most n bytes, on a rune's edge.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
