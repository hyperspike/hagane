package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/markup"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Check runs (00150, docs/design/check-runs.md): a status, a conclusion,
// an output and annotations. Each write also writes a commit status of
// the run's name, which required checks, the merge queue and auto-merge
// read.

const maxCheckAnnotations = 1000

// statusOfRun is a run's commit status: its state and description.
func statusOfRun(status, conclusion, title string) (string, string) {
	st := "pending"
	switch conclusion {
	case "success", "neutral", "skipped":
		st = "success"
	case "cancelled":
		st = "error"
	case "failure", "timed_out", "action_required":
		st = "failure"
	}
	d := title
	if d == "" {
		d = map[string]string{"queued": "Queued", "in_progress": "In progress"}[status]
		if conclusion != "" {
			d = strings.ToUpper(conclusion[:1]) + strings.ReplaceAll(conclusion[1:], "_", " ")
		}
	}
	return st, d
}

// runFields are a run's fields as a create or update leaves them.
type runFields struct {
	status, conclusion, title, summary, text, details, external string
	started, completed                                          *time.Time
	annotations                                                 []api.NewCheckAnnotation
}

// check validates what the caller sent: a conclusion completes, and
// completed needs one.
func (f *runFields) check(now time.Time) error {
	if f.conclusion != "" {
		f.status = "completed"
	}
	switch f.status {
	case "queued", "in_progress", "completed":
	default:
		return invalid("status", "queued, in_progress or completed")
	}
	if f.status == "completed" && f.conclusion == "" {
		return invalid("conclusion", "a completed run has one")
	}
	if f.details != "" {
		u, err := url.Parse(f.details)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return invalid("details_url", "an http or https URL")
		}
	}
	if f.status != "queued" && f.started == nil {
		f.started = &now
	}
	if f.status == "completed" && f.completed == nil {
		f.completed = &now
	}
	if f.status != "completed" {
		f.completed = nil
	}
	for i, a := range f.annotations {
		at := fmt.Sprintf("output.annotations[%d]", i)
		switch {
		case a.Path == "" || strings.HasPrefix(a.Path, "/") || strings.Contains("/"+a.Path+"/", "/../"):
			return invalid(at+".path", "a path in the repo, without a leading /")
		case a.StartLine < 1 || a.EndLine < a.StartLine:
			return invalid(at+".end_line", "at least start_line")
		case (a.StartColumn != 0 || a.EndColumn != 0) && a.StartLine != a.EndLine:
			return invalid(at+".start_column", "only on one line")
		case a.EndColumn != 0 && a.EndColumn < a.StartColumn:
			return invalid(at+".end_column", "at least start_column")
		case a.EndLine > math.MaxInt32:
			return invalid(at+".end_line", fmt.Sprintf("at most %d", math.MaxInt32))
		case a.StartColumn < 0 || a.StartColumn > math.MaxInt32 || a.EndColumn > math.MaxInt32:
			return invalid(at+".start_column", fmt.Sprintf("1 to %d", math.MaxInt32))
		}
	}
	return nil
}

func (s *Server) CreateCheckRun(ctx context.Context, req api.CreateCheckRunRequestObject) (api.CreateCheckRunResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	b := req.Body
	now := s.now()
	f := runFields{status: "queued", title: b.Output.Title, summary: b.Output.Summary, text: b.Output.Text,
		details: b.DetailsUrl, external: b.ExternalId, annotations: b.Output.Annotations}
	if b.Status != nil {
		f.status = string(*b.Status)
	}
	if b.Conclusion != nil {
		f.conclusion = string(*b.Conclusion)
	}
	if !b.StartedAt.IsZero() {
		f.started = &b.StartedAt
	}
	if !b.CompletedAt.IsZero() {
		f.completed = &b.CompletedAt
	}
	name := strings.TrimSpace(b.Name)
	if name == "" {
		return nil, invalid("name", "a name")
	}
	if err := f.check(now); err != nil {
		return nil, err
	}
	cs, _, _, err := s.git.ListCommits(ctx, sc.repo.key(), b.HeadSha, "", "", 1)
	if err != nil {
		return nil, gitError(err)
	}
	if len(cs) == 0 || cs[0].Id != b.HeadSha {
		return nil, problem(http.StatusNotFound, "not_found", "The repository has no such commit.")
	}
	actor, behalf := sc.actor()
	row, err := q(ctx).CreateCheckRun(ctx, db.CreateCheckRunParams{RepoID: sc.rid, HeadSha: b.HeadSha, Name: name, Status: f.status,
		Conclusion: f.conclusion, Title: f.title, Summary: f.summary, Text: f.text, DetailsUrl: f.details, ExternalID: f.external,
		StartedAt: f.started, CompletedAt: f.completed, CreatorID: actor, OnBehalfOf: behalf, At: now})
	if err != nil {
		return nil, internalError(err)
	}
	if err := s.runWritten(ctx, sc.rid, row, f.annotations, true, actor, behalf); err != nil {
		return nil, err
	}
	out, err := s.checkRunAPI(ctx, row)
	if err != nil {
		return nil, err
	}
	if err := s.checkEvents(ctx, sc.rid, nil, row, out); err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "commit:"+row.HeadSha, map[string]any{"check_run": row.ID, "name": row.Name, "status": row.Status,
		"conclusion": row.Conclusion}
	return api.CreateCheckRun201JSONResponse(out), nil
}

func (s *Server) UpdateCheckRun(ctx context.Context, req api.UpdateCheckRunRequestObject) (api.UpdateCheckRunResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	old, err := q(ctx).GetCheckRun(ctx, db.GetCheckRunParams{ID: req.CheckRunId, RepoID: sc.rid})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, notFound()
	} else if err != nil {
		return nil, internalError(err)
	}
	actor, behalf := sc.actor()
	if old.JobID != nil || old.CreatorID == nil || actor == nil || *old.CreatorID != *actor {
		return nil, problem(http.StatusForbidden, "not_yours", "Only the check run's creator may update it; an Actions job's follows its job.")
	}
	b := req.Body
	f := runFields{status: old.Status, conclusion: old.Conclusion, title: old.Title, summary: old.Summary, text: old.Text,
		details: old.DetailsUrl, external: old.ExternalID, started: old.StartedAt, completed: old.CompletedAt}
	if b.Status != nil {
		f.status = string(*b.Status)
		if f.status != "completed" {
			f.conclusion = ""
		}
	}
	if b.Conclusion != nil {
		f.conclusion = string(*b.Conclusion)
	}
	if old.Status == "completed" && f.status != "completed" {
		return nil, problem(http.StatusConflict, "completed", "The check run is completed; post a new one to check again.")
	}
	if b.StartedAt != nil {
		f.started = b.StartedAt
	}
	if b.CompletedAt != nil {
		f.completed = b.CompletedAt
	}
	if b.DetailsUrl != nil {
		f.details = *b.DetailsUrl
	}
	if b.ExternalId != nil {
		f.external = *b.ExternalId
	}
	if o := b.Output; o != nil {
		if o.Title != "" {
			f.title = o.Title
		}
		if o.Summary != "" {
			f.summary = o.Summary
		}
		if o.Text != "" {
			f.text = o.Text
		}
		f.annotations = o.Annotations
	}
	if err := f.check(s.now()); err != nil {
		return nil, err
	}
	row, err := q(ctx).UpdateCheckRun(ctx, db.UpdateCheckRunParams{ID: old.ID, RepoID: sc.rid, Status: f.status, Conclusion: f.conclusion,
		Title: f.title, Summary: f.summary, Text: f.text, DetailsUrl: f.details, ExternalID: f.external, StartedAt: f.started,
		CompletedAt: f.completed, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	changed := row.Status != old.Status || row.Conclusion != old.Conclusion || row.Title != old.Title || row.DetailsUrl != old.DetailsUrl
	if err := s.runWritten(ctx, sc.rid, row, f.annotations, changed, actor, behalf); err != nil {
		return nil, err
	}
	out, err := s.checkRunAPI(ctx, row)
	if err != nil {
		return nil, err
	}
	if err := s.checkEvents(ctx, sc.rid, &old, row, out); err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "commit:"+row.HeadSha, map[string]any{"check_run": row.ID, "name": row.Name, "status": row.Status,
		"conclusion": row.Conclusion, "annotations": len(f.annotations)}
	return api.UpdateCheckRun200JSONResponse(out), nil
}

// runWritten adds a write's annotations to its run, and, when the run's
// status changed, writes the commit status that mirrors it.
func (s *Server) runWritten(ctx context.Context, rid uuid.UUID, row db.CheckRun, as []api.NewCheckAnnotation, status bool,
	actor, behalf *uuid.UUID) error {
	if len(as) > 0 {
		counts, err := q(ctx).CountCheckAnnotations(ctx, []uuid.UUID{row.ID})
		if err != nil {
			return internalError(err)
		}
		n := 0
		for _, c := range counts {
			n += int(c.N)
		}
		if n+len(as) > maxCheckAnnotations {
			return problem(http.StatusConflict, "too_many_annotations",
				fmt.Sprintf("The check run has %d annotations; it may have %d.", n, maxCheckAnnotations))
		}
		for _, a := range as {
			if err := q(ctx).AddCheckAnnotation(ctx, db.AddCheckAnnotationParams{CheckRunID: row.ID, RepoID: rid, Path: a.Path,
				StartLine: int32(a.StartLine), EndLine: int32(a.EndLine), StartColumn: int32(a.StartColumn), EndColumn: int32(a.EndColumn), // #nosec G115 -- runFields.check keeps lines and columns within int32
				Level: string(a.AnnotationLevel), Title: a.Title, Message: a.Message, RawDetails: a.RawDetails}); err != nil {
				return internalError(err)
			}
		}
	}
	if !status {
		return nil
	}
	n, err := q(ctx).CountCommitStatuses(ctx, db.CountCommitStatusesParams{RepoID: rid, Sha: row.HeadSha})
	if err != nil {
		return internalError(err)
	}
	if n >= maxStatuses {
		return problem(http.StatusConflict, "too_many_statuses", fmt.Sprintf("The commit has %d statuses, the most it may have.", maxStatuses))
	}
	state, desc := statusOfRun(row.Status, row.Conclusion, row.Title)
	if len(desc) > 1024 {
		desc = desc[:1024]
	}
	cs, err := q(ctx).CreateRunStatus(ctx, db.CreateRunStatusParams{RepoID: rid, Sha: row.HeadSha, Context: row.Name, State: state,
		Description: desc, TargetUrl: row.DetailsUrl, CreatorID: actor, OnBehalfOf: behalf, At: s.now(), CheckRunID: &row.ID})
	if err != nil {
		return internalError(err)
	}
	if state == "success" {
		if err := s.nudgeAutoMerge(ctx, rid, row.HeadSha); err != nil {
			return internalError(err)
		}
	}
	by, err := refs(ctx, idsOf(cs.CreatorID))
	if err != nil {
		return internalError(err)
	}
	emit(ctx, "status.created", "repo.contents.read", map[string]any{"status": statusAPI(cs, by), "sha": row.HeadSha})
	return nil
}

// maxCheckEventText is how much of a run's summary and of its text its
// events carry, as a release's carry of its notes.
const maxCheckEventText = 10000

// cutText is the first n bytes of t, whole characters only.
func cutText(t string, n int) string {
	if len(t) <= n {
		return t
	}
	for t = t[:n]; !utf8.ValidString(t); t = t[:len(t)-1] {
	}
	return t
}

func stamp(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// checkRunEventOf is row as its events carry it.
func checkRunEventOf(row db.CheckRun, out api.CheckRun) checkRunEvent {
	e := checkRunEvent{ID: row.ID.String(), Name: row.Name, HeadSha: row.HeadSha, Status: row.Status, Conclusion: row.Conclusion,
		Title: row.Title, Summary: cutText(row.Summary, maxCheckEventText), Text: cutText(row.Text, maxCheckEventText),
		DetailsURL: row.DetailsUrl, ExternalID: row.ExternalID, StartedAt: stamp(row.StartedAt), CompletedAt: stamp(row.CompletedAt)}
	e.Annotations.Notice, e.Annotations.Warning, e.Annotations.Failure = out.Annotations.Notice, out.Annotations.Warning, out.Annotations.Failure
	return e
}

// asMap is v's JSON as an event's payload.
func asMap(v any) map[string]any {
	b, _ := json.Marshal(v)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

// checkEvents queues a write's check_run.* events: created for a new run,
// completed for one that this write completed, and check_suite.completed
// when that was the last of its creator's runs on the commit (the latest
// of each name) still going. old is the run before an update. Actions'
// jobs' runs have none: workflow_job.* says what they do.
func (s *Server) checkEvents(ctx context.Context, rid uuid.UUID, old *db.CheckRun, row db.CheckRun, out api.CheckRun) error {
	if row.JobID != nil {
		return nil
	}
	suite := checkSuiteEvent{ID: checkSuiteID(rid, row.HeadSha, row.CreatorID).String(), HeadSha: row.HeadSha}
	suite.Creator.Login = out.Creator.Login
	run := checkRunEventOf(row, out)
	payload := func() map[string]any {
		return map[string]any{"check_run": asMap(run), "check_suite": asMap(suite), "sha": row.HeadSha}
	}
	if old == nil {
		emit(ctx, "check_run.created", "repo.contents.read", payload())
	}
	if row.Status != "completed" || old != nil && old.Status == "completed" {
		return nil
	}
	emit(ctx, "check_run.completed", "repo.contents.read", payload())
	rows, err := q(ctx).LatestCheckRuns(ctx, db.LatestCheckRunsParams{RepoID: rid, HeadSha: row.HeadSha})
	if err != nil {
		return internalError(err)
	}
	var conclusions []string
	first, last := row.CreatedAt, row.UpdatedAt
	for _, r := range rows {
		if r.JobID != nil || (r.CreatorID == nil) != (row.CreatorID == nil) || r.CreatorID != nil && *r.CreatorID != *row.CreatorID {
			continue
		}
		if r.Status != "completed" {
			return nil // still going
		}
		conclusions = append(conclusions, r.Conclusion)
		if r.CreatedAt.Before(first) {
			first = r.CreatedAt
		}
		if r.UpdatedAt.After(last) {
			last = r.UpdatedAt
		}
	}
	if len(conclusions) == 0 {
		return nil // a newer run of its name is someone else's
	}
	suite.Status, suite.Conclusion, suite.CheckRuns = "completed", suiteConclusion(conclusions), len(conclusions)
	suite.CreatedAt, suite.UpdatedAt = stamp(&first), stamp(&last)
	emit(ctx, "check_suite.completed", "repo.contents.read", map[string]any{"check_suite": asMap(suite), "sha": row.HeadSha})
	return nil
}

// RerequestCheckRun asks a run's creator to run it again: an event, and
// on: check_run's rerequested.
func (s *Server) RerequestCheckRun(ctx context.Context, req api.RerequestCheckRunRequestObject) (api.RerequestCheckRunResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	row, err := q(ctx).GetCheckRun(ctx, db.GetCheckRunParams{ID: req.CheckRunId, RepoID: sc.rid})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, notFound()
	} else if err != nil {
		return nil, internalError(err)
	}
	if row.JobID != nil {
		return nil, problem(http.StatusConflict, "actions_job", "It's an Actions job's check run: rerun the job.")
	}
	out, err := s.checkRunAPI(ctx, row)
	if err != nil {
		return nil, err
	}
	suite := checkSuiteEvent{ID: checkSuiteID(sc.rid, row.HeadSha, row.CreatorID).String(), HeadSha: row.HeadSha}
	suite.Creator.Login = out.Creator.Login
	emit(ctx, "check_run.rerequested", "repo.contents.read", map[string]any{"check_run": asMap(checkRunEventOf(row, out)),
		"check_suite": asMap(suite), "sha": row.HeadSha})
	st := stateFrom(ctx)
	st.resource, st.detail = "commit:"+row.HeadSha, map[string]any{"check_run": row.ID, "name": row.Name}
	return api.RerequestCheckRun204Response{}, nil
}

func (s *Server) GetCheckRun(ctx context.Context, req api.GetCheckRunRequestObject) (api.GetCheckRunResponseObject, error) {
	sc := s.issueScope(ctx)
	row, err := q(ctx).GetCheckRun(ctx, db.GetCheckRunParams{ID: req.CheckRunId, RepoID: sc.rid})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, notFound()
	} else if err != nil {
		return nil, internalError(err)
	}
	out, err := s.checkRunAPI(ctx, row)
	if err != nil {
		return nil, err
	}
	if req.Params.Render == api.GetCheckRunParamsRenderRenderHTML && (out.Summary != "" || out.Text != "") {
		repo := s.repoFrom(ctx)
		base := markup.Base{Owner: repo.Owner, Repo: repo.Name, Ref: row.HeadSha,
			Raw: mountFrom(ctx) + "/repos/" + url.PathEscape(repo.Owner) + "/" + url.PathEscape(repo.Name) + "/raw"}
		for _, x := range []struct {
			src  string
			into *string
		}{{out.Summary, &out.SummaryHtml}, {out.Text, &out.TextHtml}} {
			if x.src == "" {
				continue
			}
			if *x.into, err = s.render(ctx, x.src, base); err != nil {
				return nil, internalError(err)
			}
		}
	}
	return api.GetCheckRun200JSONResponse(out), nil
}

func (s *Server) ListCommitCheckRuns(ctx context.Context, req api.ListCommitCheckRunsRequestObject) (api.ListCommitCheckRunsResponseObject, error) {
	sc := s.issueScope(ctx)
	rows, err := q(ctx).LatestCheckRuns(ctx, db.LatestCheckRunsParams{RepoID: sc.rid, HeadSha: req.Sha})
	if err != nil {
		return nil, internalError(err)
	}
	if len(rows) == 0 {
		cs, _, _, err := s.git.ListCommits(ctx, sc.repo.key(), req.Sha, "", "", 1)
		if err != nil {
			return nil, gitError(err)
		}
		if len(cs) == 0 || cs[0].Id != req.Sha {
			return nil, problem(http.StatusNotFound, "not_found", "The repository has no such commit.")
		}
	}
	out := api.CheckRunList{Sha: req.Sha, CheckRuns: []api.CheckRun{}}
	runs, err := s.checkRunsAPI(ctx, rows)
	if err != nil {
		return nil, err
	}
	out.CheckRuns = runs
	return api.ListCommitCheckRuns200JSONResponse(out), nil
}

func (s *Server) ListCheckRunAnnotations(ctx context.Context, req api.ListCheckRunAnnotationsRequestObject) (api.ListCheckRunAnnotationsResponseObject, error) {
	sc := s.issueScope(ctx)
	if _, err := q(ctx).GetCheckRun(ctx, db.GetCheckRunParams{ID: req.CheckRunId, RepoID: sc.rid}); errors.Is(err, pgx.ErrNoRows) {
		return nil, notFound()
	} else if err != nil {
		return nil, internalError(err)
	}
	if err := s.checkHidden(ctx, req.CheckRunId); err != nil {
		return nil, err
	}
	c, err := cursorOr(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	var after int64
	if c != "" {
		if after, err = strconv.ParseInt(c, 10, 64); err != nil {
			return nil, problem(http.StatusBadRequest, "invalid_cursor", "The cursor is not one this API issued.")
		}
	}
	lim := limitOr(req.Params.Limit)
	rows, err := q(ctx).ListCheckAnnotations(ctx, db.ListCheckAnnotationsParams{CheckRunID: req.CheckRunId, After: after, Lim: int32(lim + 1)}) // #nosec G115 -- lim is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	page := api.CheckAnnotationPage{Items: []api.CheckAnnotation{}}
	for i, r := range rows {
		if i == lim {
			next := encodeCursor(strconv.FormatInt(rows[i-1].ID, 10))
			page.NextCursor = next
			break
		}
		page.Items = append(page.Items, api.CheckAnnotation{Id: r.ID, Path: r.Path, StartLine: int(r.StartLine), EndLine: int(r.EndLine),
			StartColumn: int(r.StartColumn), EndColumn: int(r.EndColumn), AnnotationLevel: api.AnnotationLevel(r.Level), Title: r.Title,
			Message: r.Message, RawDetails: r.RawDetails})
	}
	return api.ListCheckRunAnnotations200JSONResponse(page), nil
}

func (s *Server) checkRunAPI(ctx context.Context, r db.CheckRun) (api.CheckRun, error) {
	out, err := s.checkRunsAPI(ctx, []db.CheckRun{r})
	if err != nil {
		return api.CheckRun{}, err
	}
	return out[0], nil
}

// checkRunsAPI are runs as the API has them: their annotations counted,
// their creators and Actions jobs looked up.
func (s *Server) checkRunsAPI(ctx context.Context, rows []db.CheckRun) ([]api.CheckRun, error) {
	ids, creators := make([]uuid.UUID, len(rows)), []uuid.UUID{}
	for i, r := range rows {
		ids[i] = r.ID
		creators = append(creators, idsOf(r.CreatorID)...)
	}
	counts, err := q(ctx).CountCheckAnnotations(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	by, err := refs(ctx, creators)
	if err != nil {
		return nil, internalError(err)
	}
	n := map[uuid.UUID]*api.CheckAnnotationCounts{}
	for _, id := range ids {
		n[id] = &api.CheckAnnotationCounts{}
	}
	for _, c := range counts {
		switch c.Level {
		case "notice":
			n[c.CheckRunID].Notice = int(c.N)
		case "warning":
			n[c.CheckRunID].Warning = int(c.N)
		case "failure":
			n[c.CheckRunID].Failure = int(c.N)
		}
	}
	hidden, err := s.checksHidden(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]api.CheckRun, 0, len(rows))
	for _, r := range rows {
		if hidden[r.ID] { // an agent's view of another's CI output
			r.Title, r.Summary, r.Text = "", "", ""
		}
		c := api.CheckRun{Id: r.ID, Name: r.Name, HeadSha: r.HeadSha, Status: api.CheckRunStatus(r.Status), Title: r.Title,
			Summary: r.Summary, Text: r.Text, DetailsUrl: r.DetailsUrl, ExternalId: r.ExternalID, Annotations: *n[r.ID],
			CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
		if r.Conclusion != "" {
			cl := api.CheckConclusion(r.Conclusion)
			c.Conclusion = &cl
		}
		if r.StartedAt != nil {
			c.StartedAt = *r.StartedAt
		}
		if r.CompletedAt != nil {
			c.CompletedAt = *r.CompletedAt
		}
		if r.CreatorID != nil {
			c.Creator = refOf(by, r.CreatorID)
		}
		if r.JobID != nil {
			j, err := q(ctx).CheckRunJob(ctx, *r.JobID)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return nil, internalError(err)
			}
			if err == nil {
				c.WorkflowJob = api.CheckRunJob{RunNumber: j.RunNumber, JobId: j.JobID}
			}
		}
		out = append(out, c)
	}
	return out, nil
}

const maxCommitAnnotations = 3000

func (s *Server) ListCommitCheckAnnotations(ctx context.Context, req api.ListCommitCheckAnnotationsRequestObject) (api.ListCommitCheckAnnotationsResponseObject, error) {
	sc := s.issueScope(ctx)
	rows, err := q(ctx).CommitCheckAnnotations(ctx, db.CommitCheckAnnotationsParams{RepoID: sc.rid, HeadSha: req.Sha, Lim: maxCommitAnnotations + 1})
	if err != nil {
		return nil, internalError(err)
	}
	if len(rows) == 0 {
		cs, _, _, err := s.git.ListCommits(ctx, sc.repo.key(), req.Sha, "", "", 1)
		if err != nil {
			return nil, gitError(err)
		}
		if len(cs) == 0 || cs[0].Id != req.Sha {
			return nil, problem(http.StatusNotFound, "not_found", "The repository has no such commit.")
		}
	}
	out := api.CommitCheckAnnotations{Sha: req.Sha, Items: []api.CommitCheckAnnotation{}, Truncated: len(rows) > maxCommitAnnotations}
	var runs []uuid.UUID
	for _, r := range rows {
		if !slices.Contains(runs, r.CheckRunID) {
			runs = append(runs, r.CheckRunID)
		}
	}
	hidden, err := s.checksHidden(ctx, runs)
	if err != nil {
		return nil, err
	}
	for i, r := range rows {
		if i == maxCommitAnnotations {
			break
		}
		if hidden[r.CheckRunID] { // where it is, not what it says
			r.Title, r.Message, r.RawDetails = "", "", ""
		}
		out.Items = append(out.Items, api.CommitCheckAnnotation{Id: r.ID, CheckRunId: r.CheckRunID, CheckRunName: r.RunName, Path: r.Path,
			StartLine: int(r.StartLine), EndLine: int(r.EndLine), StartColumn: int(r.StartColumn), EndColumn: int(r.EndColumn),
			AnnotationLevel: api.AnnotationLevel(r.Level), Title: r.Title, Message: r.Message, RawDetails: r.RawDetails})
	}
	return api.ListCommitCheckAnnotations200JSONResponse(out), nil
}
