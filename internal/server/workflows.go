package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/markup"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Actions through the API (S4 A4): runs, their jobs and logs; cancel and
// rerun; secrets and variables, at repo and org scope.

func runAPI(r db.ListWorkflowRunsRow, by map[uuid.UUID]api.PrincipalRef) api.WorkflowRun {
	out := api.WorkflowRun{Number: r.Number, Workflow: r.Workflow, Name: r.Name, Event: r.Event, Ref: r.Ref, Sha: r.Sha,
		SourceSha: r.SourceSha, Status: api.WorkflowRunStatus(r.Status), Trust: api.WorkflowRunTrust(r.Trust), Attempt: int(r.Attempt),
		Error: r.Error, CreatedAt: r.CreatedAt}
	if r.ActorID != nil {
		out.Actor = by[*r.ActorID]
	}
	out.Approval = api.WorkflowRunApproval(r.Approval)
	if r.ApprovalBy != nil {
		out.ApprovalBy = by[*r.ApprovalBy]
	}
	if r.ApprovalAt != nil {
		out.ApprovalAt = *r.ApprovalAt
	}
	if r.StartedAt != nil {
		out.StartedAt = *r.StartedAt
	}
	if r.FinishedAt != nil {
		out.FinishedAt = *r.FinishedAt
	}
	return out
}

func (s *Server) ListWorkflowRuns(ctx context.Context, req api.ListWorkflowRunsRequestObject) (api.ListWorkflowRunsResponseObject, error) {
	rid := uuid.MustParse(s.repoFrom(ctx).ID)
	c, err := cursorOr(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	var before int64
	if c != "" {
		if before, err = strconv.ParseInt(c, 10, 64); err != nil || before < 1 {
			return nil, invalid("cursor", "not a cursor this list gave")
		}
	}
	n := limitOr(req.Params.Limit)
	rows, err := q(ctx).ListWorkflowRuns(ctx, db.ListWorkflowRunsParams{Repo: rid, Before: before, Status: string(req.Params.Status),
		Event: req.Params.Event, Sha: req.Params.Sha, Workflow: req.Params.Workflow, Lim: int32(n + 1)}) // #nosec G115 -- n is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	var ids []uuid.UUID
	for _, r := range rows {
		ids = append(ids, idsOf(r.ActorID, r.ApprovalBy)...)
	}
	by, err := refs(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	page := api.WorkflowRunPage{Items: []api.WorkflowRun{}}
	for i, r := range rows {
		if i == n {
			page.NextCursor = encodeCursor(strconv.FormatInt(rows[i-1].Number, 10))
			break
		}
		page.Items = append(page.Items, runAPI(r, by))
	}
	return api.ListWorkflowRuns200JSONResponse(page), nil
}

// run is the repo's run by number, or 404.
func (s *Server) run(ctx context.Context, number int64) (db.ListWorkflowRunsRow, api.WorkflowRun, error) {
	r, err := q(ctx).GetWorkflowRun(ctx, db.GetWorkflowRunParams{Repo: uuid.MustParse(s.repoFrom(ctx).ID), Number: number})
	if store.NotFound(err) {
		return db.ListWorkflowRunsRow{}, api.WorkflowRun{}, notFound()
	}
	if err != nil {
		return db.ListWorkflowRunsRow{}, api.WorkflowRun{}, internalError(err)
	}
	row := db.ListWorkflowRunsRow(r)
	by, err := refs(ctx, idsOf(row.ActorID, row.ApprovalBy))
	if err != nil {
		return row, api.WorkflowRun{}, internalError(err)
	}
	return row, runAPI(row, by), nil
}

func (s *Server) GetWorkflowRun(ctx context.Context, req api.GetWorkflowRunRequestObject) (api.GetWorkflowRunResponseObject, error) {
	_, out, err := s.run(ctx, req.RunNumber)
	if err != nil {
		return nil, err
	}
	return api.GetWorkflowRun200JSONResponse(out), nil
}

func (s *Server) ListRunJobs(ctx context.Context, req api.ListRunJobsRequestObject) (api.ListRunJobsResponseObject, error) {
	r, _, err := s.run(ctx, req.RunNumber)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).ListRunJobs(ctx, r.ID)
	if err != nil {
		return nil, internalError(err)
	}
	page := api.WorkflowJobPage{Items: []api.WorkflowJob{}}
	for _, j := range rows {
		out := api.WorkflowJob{Id: j.ID, Key: j.JobKey, Name: j.Name, Status: api.WorkflowJobStatus(j.Status), RunsOn: j.RunsOn,
			Needs: j.Needs, Attempt: int(j.Attempts), RunnerId: j.RunnerID}
		out.Uses, out.Error = j.Uses, j.Error
		out.Environment, out.DeploymentId, out.DeploymentState = j.Environment, j.DeploymentID, api.DeploymentState(j.DeploymentState)
		if j.ParentID != nil {
			out.ParentId = *j.ParentID
		}
		if j.StartedAt != nil {
			out.StartedAt = *j.StartedAt
		}
		if j.StoppedAt != nil {
			out.FinishedAt = *j.StoppedAt
		}
		_ = json.Unmarshal(j.Steps, &out.Steps)
		nameSteps(out.Steps, j.StepNames)
		out.Secrets = j.Secrets
		page.Items = append(page.Items, out)
	}
	return api.ListRunJobs200JSONResponse(page), nil
}

// ListRunSummaries are what the run's jobs' steps wrote to their
// summaries, rendered as comments are.
func (s *Server) ListRunSummaries(ctx context.Context, req api.ListRunSummariesRequestObject) (api.ListRunSummariesResponseObject, error) {
	r, _, err := s.run(ctx, req.RunNumber)
	if err != nil {
		return nil, err
	}
	if err := s.ciHidden(ctx, &r.ID, nil, nil); err != nil {
		return nil, err
	}
	rows, err := q(ctx).ListRunSummaries(ctx, r.ID)
	if err != nil {
		return nil, internalError(err)
	}
	repo := s.repoFrom(ctx)
	base := markup.Base{Owner: repo.Owner, Repo: repo.Name, Ref: r.Sha,
		Raw: mountFrom(ctx) + "/repos/" + url.PathEscape(repo.Owner) + "/" + url.PathEscape(repo.Name) + "/raw"}
	page := api.StepSummaryPage{Items: []api.StepSummary{}}
	xs := make([]markupSource, len(rows))
	for i, x := range rows {
		xs[i] = markupSource{x.Content, base}
	}
	html, err := s.renderAll(ctx, xs)
	if err != nil {
		return nil, internalError(err)
	}
	for i, x := range rows {
		page.Items = append(page.Items, api.StepSummary{JobId: x.JobID, JobName: x.JobName, Step: int(x.Step), BodyHtml: html[i]})
	}
	return api.ListRunSummaries200JSONResponse(page), nil
}

const (
	logLimit    = 1000
	logMaxLimit = 10000
)

func (s *Server) GetJobLogs(ctx context.Context, req api.GetJobLogsRequestObject) (api.GetJobLogsResponseObject, error) {
	from, err := logCursor(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	n := req.Params.Limit
	if n == 0 {
		n = logLimit
	}
	if err := s.ciHidden(ctx, nil, &req.JobId, nil); err != nil {
		return nil, err
	}
	out, _, err := jobLog(ctx, q(ctx), uuid.MustParse(s.repoFrom(ctx).ID), req.JobId, req.Params.Attempt, from, min(n, logMaxLimit))
	if err != nil {
		return nil, err
	}
	return api.GetJobLogs200JSONResponse(out), nil
}

// logCursor is where a log's cursor says to read from.
func logCursor(cursor string) (int64, error) {
	c, err := cursorOr(cursor)
	if err != nil || c == "" {
		return 0, err
	}
	from, err := strconv.ParseInt(c, 10, 64)
	if err != nil || from < 0 {
		return 0, invalid("cursor", "not a cursor this log gave")
	}
	return from, nil
}

// jobLog is up to n lines of a job's attempt (0 for the latest) from line
// from, read with qs, which runs as the caller.
func jobLog(ctx context.Context, qs *db.Queries, rid uuid.UUID, job int64, attempt int, from int64, n int) (api.JobLog, int64, error) {
	if attempt < 0 || attempt > math.MaxInt32 {
		return api.JobLog{}, 0, notFound() // no job has run that often
	}
	t, err := qs.JobTaskFor(ctx, db.JobTaskForParams{Job: job, Repo: rid, Attempt: int32(attempt)})
	if store.NotFound(err) {
		// A job that hasn't run has an empty log; one that isn't there is 404.
		ok, err := qs.JobExists(ctx, db.JobExistsParams{Job: job, Repo: rid})
		if err != nil {
			return api.JobLog{}, 0, internalError(err)
		}
		if !ok || attempt != 0 {
			return api.JobLog{}, 0, notFound()
		}
		return api.JobLog{Lines: []api.JobLogLine{}, NextCursor: encodeCursor(strconv.FormatInt(from, 10))}, 0, nil
	}
	if err != nil {
		return api.JobLog{}, 0, internalError(err)
	}
	rows, err := qs.JobLogLines(ctx, db.JobLogLinesParams{Task: t.ID, FromIdx: from, Lim: int32(n)}) // #nosec G115 -- every caller caps n at logMaxLimit (10000)
	if err != nil {
		return api.JobLog{}, 0, internalError(err)
	}
	out := api.JobLog{Lines: []api.JobLogLine{}}
	next := from
	for _, l := range rows {
		out.Lines = append(out.Lines, api.JobLogLine{Index: l.Idx, At: l.At, Content: l.Content})
		next = l.Idx + 1
	}
	out.NextCursor = encodeCursor(strconv.FormatInt(next, 10))
	out.Complete = t.LogSealed && len(rows) < n
	return out, t.ID, nil
}

// runChange is cancel's or rerun's answer: the run as it is now, or why
// not.
func (s *Server) runChange(ctx context.Context, number int64, result string, err error) (api.WorkflowRun, error) {
	if err != nil {
		return api.WorkflowRun{}, internalError(err)
	}
	switch result {
	case "":
		return api.WorkflowRun{}, notFound()
	case "finished":
		return api.WorkflowRun{}, problem(http.StatusConflict, "finished", "The run has finished.")
	case "running":
		return api.WorkflowRun{}, problem(http.StatusConflict, "running", "The run is still running; cancel it first.")
	case "nothing":
		return api.WorkflowRun{}, problem(http.StatusConflict, "nothing_failed", "No job of the run failed or was cancelled.")
	case "not_waiting":
		return api.WorkflowRun{}, problem(http.StatusConflict, "not_waiting", "The run isn't waiting for approval.")
	case "agent":
		return api.WorkflowRun{}, problem(http.StatusConflict, "agent_run",
			"An agent's run is approved once: its workflow_policy, not a standing grant, says which wait.")
	case "no_actor":
		return api.WorkflowRun{}, problem(http.StatusConflict, "no_actor", "The run's poster is gone: approve it once.")
	}
	_, out, err := s.run(ctx, number)
	if err != nil {
		return api.WorkflowRun{}, err
	}
	st := stateFrom(ctx)
	st.resource = "workflow_run:" + s.repoFrom(ctx).ID + "/" + strconv.FormatInt(number, 10)
	st.detail = map[string]any{"number": number, "attempt": out.Attempt, "workflow": out.Workflow, "result": result}
	return out, nil
}

func (s *Server) CancelWorkflowRun(ctx context.Context, req api.CancelWorkflowRunRequestObject) (api.CancelWorkflowRunResponseObject, error) {
	res, err := q(ctx).ActionsCancel(ctx, db.ActionsCancelParams{Repo: uuid.MustParse(s.repoFrom(ctx).ID), Number: req.RunNumber, Now: s.now()})
	out, err := s.runChange(ctx, req.RunNumber, res, err)
	if err != nil {
		return nil, err
	}
	return api.CancelWorkflowRun202JSONResponse(out), nil
}

func (s *Server) rerun(ctx context.Context, number int64, failed bool) (api.WorkflowRun, error) {
	res, err := q(ctx).ActionsRerun(ctx, db.ActionsRerunParams{Repo: uuid.MustParse(s.repoFrom(ctx).ID), Number: number,
		FailedOnly: failed, Now: s.now()})
	out, err := s.runChange(ctx, number, res, err)
	if err == nil {
		stateFrom(ctx).detail["failed_only"] = failed
		// A job run again deploys again: one its environment won't take
		// fails now.
		if _, err := q(ctx).DeploymentsSettle(ctx, db.DeploymentsSettleParams{Now: s.now()}); err != nil {
			return out, internalError(err)
		}
	}
	return out, err
}

func (s *Server) RerunWorkflowRun(ctx context.Context, req api.RerunWorkflowRunRequestObject) (api.RerunWorkflowRunResponseObject, error) {
	out, err := s.rerun(ctx, req.RunNumber, false)
	if err != nil {
		return nil, err
	}
	return api.RerunWorkflowRun201JSONResponse(out), nil
}

func (s *Server) RerunFailedJobs(ctx context.Context, req api.RerunFailedJobsRequestObject) (api.RerunFailedJobsResponseObject, error) {
	out, err := s.rerun(ctx, req.RunNumber, true)
	if err != nil {
		return nil, err
	}
	return api.RerunFailedJobs201JSONResponse(out), nil
}

func (s *Server) ApproveWorkflowRun(ctx context.Context, req api.ApproveWorkflowRunRequestObject) (api.ApproveWorkflowRunResponseObject, error) {
	always := req.Body != nil && req.Body.Always
	res, err := q(ctx).ActionsApprove(ctx, db.ActionsApproveParams{Repo: uuid.MustParse(s.repoFrom(ctx).ID), Number: req.RunNumber,
		Always: always, Now: s.now()})
	out, err := s.runChange(ctx, req.RunNumber, res, err)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.detail["always"] = always
	if always && out.Actor.Login != "" {
		st.detail["trusted"] = out.Actor.Login
	}
	return api.ApproveWorkflowRun200JSONResponse(out), nil
}

func (s *Server) DenyWorkflowRun(ctx context.Context, req api.DenyWorkflowRunRequestObject) (api.DenyWorkflowRunResponseObject, error) {
	res, err := q(ctx).ActionsDeny(ctx, db.ActionsDenyParams{Repo: uuid.MustParse(s.repoFrom(ctx).ID), Number: req.RunNumber, Now: s.now()})
	out, err := s.runChange(ctx, req.RunNumber, res, err)
	if err != nil {
		return nil, err
	}
	return api.DenyWorkflowRun200JSONResponse(out), nil
}

func (s *Server) ListActionsTrusted(ctx context.Context, _ api.ListActionsTrustedRequestObject) (api.ListActionsTrustedResponseObject, error) {
	rows, err := q(ctx).ListActionsTrust(ctx, uuid.MustParse(s.repoFrom(ctx).ID))
	if err != nil {
		return nil, internalError(err)
	}
	var ids []uuid.UUID
	for _, r := range rows {
		ids = append(ids, idsOf(&r.PrincipalID, r.GrantedBy)...)
	}
	by, err := refs(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	page := api.ActionsTrustPage{Items: []api.ActionsTrust{}}
	for _, r := range rows {
		t := api.ActionsTrust{User: by[r.PrincipalID], CreatedAt: r.CreatedAt}
		if r.GrantedBy != nil {
			t.GrantedBy = by[*r.GrantedBy]
		}
		page.Items = append(page.Items, t)
	}
	return api.ListActionsTrusted200JSONResponse(page), nil
}

func (s *Server) RemoveActionsTrust(ctx context.Context, req api.RemoveActionsTrustRequestObject) (api.RemoveActionsTrustResponseObject, error) {
	res, err := q(ctx).ActionsUntrust(ctx, db.ActionsUntrustParams{Repo: uuid.MustParse(s.repoFrom(ctx).ID), Login: req.Login})
	if err != nil {
		return nil, internalError(err)
	}
	if res != "true" {
		return nil, notFound()
	}
	st := stateFrom(ctx)
	st.resource = "actions_trust:" + s.repoFrom(ctx).ID + "/" + strings.ToLower(req.Login)
	st.detail = map[string]any{"login": req.Login}
	return api.RemoveActionsTrust204Response{}, nil
}

// --- secrets and variables ---

// actionsScope is where secrets and variables live: an org, or one of its
// repos.
type actionsScope struct {
	org  uuid.UUID
	repo *uuid.UUID
}

func (a actionsScope) id() uuid.UUID {
	if a.repo != nil {
		return *a.repo
	}
	return a.org
}

func (s *Server) repoActionsScope(ctx context.Context) actionsScope {
	r := s.repoFrom(ctx)
	rid := uuid.MustParse(r.ID)
	return actionsScope{org: uuid.MustParse(r.OrgID), repo: &rid}
}

func orgActionsScope(ctx context.Context, org string) (actionsScope, error) {
	oid, err := orgID(ctx, org)
	return actionsScope{org: oid}, err
}

// actionsName is a secret's or variable's name, uppercased; the spec's
// pattern has been checked.
func actionsName(name string) (string, error) {
	n := strings.ToUpper(name)
	for _, p := range []string{"GITHUB_", "GITEA_", "FORGEJO_"} {
		if strings.HasPrefix(n, p) {
			return "", invalid("name", "can't start with "+p)
		}
	}
	return n, nil
}

func (s *Server) listSecrets(ctx context.Context, sc actionsScope) (api.ActionsSecretPage, error) {
	rows, err := q(ctx).ListActionsSecrets(ctx, db.ListActionsSecretsParams{Org: sc.org, Repo: sc.repo})
	if err != nil {
		return api.ActionsSecretPage{}, internalError(err)
	}
	page := api.ActionsSecretPage{Items: []api.ActionsSecret{}}
	for _, r := range rows {
		page.Items = append(page.Items, api.ActionsSecret{Name: r.Name, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt})
	}
	return page, nil
}

func (s *Server) listVariables(ctx context.Context, sc actionsScope) (api.ActionsVariablePage, error) {
	rows, err := q(ctx).ListActionsVariables(ctx, db.ListActionsVariablesParams{Org: sc.org, Repo: sc.repo})
	if err != nil {
		return api.ActionsVariablePage{}, internalError(err)
	}
	page := api.ActionsVariablePage{Items: []api.ActionsVariable{}}
	for _, r := range rows {
		page.Items = append(page.Items, api.ActionsVariable{Name: r.Name, Value: r.Value, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt})
	}
	return page, nil
}

// put sets a secret (sealed) or variable; made says it's new.
func (s *Server) put(ctx context.Context, sc actionsScope, kind, name, value string) (made bool, err error) {
	n, err := actionsName(name)
	if err != nil {
		return false, err
	}
	if !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
		return false, invalid("value", "must be UTF-8 text")
	}
	stored := value
	if kind == "secret" {
		if value == "" {
			return false, invalid("value", "can't be empty")
		}
		if stored, err = s.seal.Seal(ctx, value, actions.SecretAAD(sc.id(), n)); err != nil {
			if errors.Is(err, secrets.ErrNoStore) {
				return false, problem(http.StatusServiceUnavailable, "no_secret_store",
					"This server has no secret store to keep the secret in (HAGANE_BAO_ADDR).")
			}
			slog.ErrorContext(ctx, "secrets: seal an Actions secret", "err", err)
			return false, problem(http.StatusServiceUnavailable, "secret_store_unavailable", "The secret store didn't answer. Try again.")
		}
	}
	res, err := q(ctx).ActionsPut(ctx, db.ActionsPutParams{Kind: kind, Org: sc.org, Repo: sc.repo, Name: n, Value: stored, Now: s.now()})
	if err != nil {
		return false, internalError(err)
	}
	if res == "" {
		return false, notFound()
	}
	st := stateFrom(ctx)
	st.resource = fmt.Sprintf("actions_%s:%s/%s", kind, sc.id(), n)
	st.detail = map[string]any{"name": n, "created": res == "true"}
	return res == "true", nil
}

func (s *Server) remove(ctx context.Context, sc actionsScope, kind, name string) error {
	n := strings.ToUpper(name)
	res, err := q(ctx).ActionsDelete(ctx, db.ActionsDeleteParams{Kind: kind, Org: sc.org, Repo: sc.repo, Name: n})
	if err != nil {
		return internalError(err)
	}
	if res != "true" {
		return notFound()
	}
	st := stateFrom(ctx)
	st.resource = fmt.Sprintf("actions_%s:%s/%s", kind, sc.id(), n)
	st.detail = map[string]any{"name": n}
	return nil
}

func (s *Server) ListRepoSecrets(ctx context.Context, _ api.ListRepoSecretsRequestObject) (api.ListRepoSecretsResponseObject, error) {
	p, err := s.listSecrets(ctx, s.repoActionsScope(ctx))
	if err != nil {
		return nil, err
	}
	return api.ListRepoSecrets200JSONResponse(p), nil
}

func (s *Server) ListOrgSecrets(ctx context.Context, req api.ListOrgSecretsRequestObject) (api.ListOrgSecretsResponseObject, error) {
	sc, err := orgActionsScope(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	p, err := s.listSecrets(ctx, sc)
	if err != nil {
		return nil, err
	}
	return api.ListOrgSecrets200JSONResponse(p), nil
}

func (s *Server) PutRepoSecret(ctx context.Context, req api.PutRepoSecretRequestObject) (api.PutRepoSecretResponseObject, error) {
	made, err := s.put(ctx, s.repoActionsScope(ctx), "secret", req.Name, req.Body.Value)
	if err != nil {
		return nil, err
	}
	if made {
		return api.PutRepoSecret201Response{}, nil
	}
	return api.PutRepoSecret204Response{}, nil
}

func (s *Server) PutOrgSecret(ctx context.Context, req api.PutOrgSecretRequestObject) (api.PutOrgSecretResponseObject, error) {
	sc, err := orgActionsScope(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	made, err := s.put(ctx, sc, "secret", req.Name, req.Body.Value)
	if err != nil {
		return nil, err
	}
	if made {
		return api.PutOrgSecret201Response{}, nil
	}
	return api.PutOrgSecret204Response{}, nil
}

func (s *Server) DeleteRepoSecret(ctx context.Context, req api.DeleteRepoSecretRequestObject) (api.DeleteRepoSecretResponseObject, error) {
	if err := s.remove(ctx, s.repoActionsScope(ctx), "secret", req.Name); err != nil {
		return nil, err
	}
	return api.DeleteRepoSecret204Response{}, nil
}

func (s *Server) DeleteOrgSecret(ctx context.Context, req api.DeleteOrgSecretRequestObject) (api.DeleteOrgSecretResponseObject, error) {
	sc, err := orgActionsScope(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if err := s.remove(ctx, sc, "secret", req.Name); err != nil {
		return nil, err
	}
	return api.DeleteOrgSecret204Response{}, nil
}

func (s *Server) ListRepoVariables(ctx context.Context, _ api.ListRepoVariablesRequestObject) (api.ListRepoVariablesResponseObject, error) {
	p, err := s.listVariables(ctx, s.repoActionsScope(ctx))
	if err != nil {
		return nil, err
	}
	return api.ListRepoVariables200JSONResponse(p), nil
}

func (s *Server) ListOrgVariables(ctx context.Context, req api.ListOrgVariablesRequestObject) (api.ListOrgVariablesResponseObject, error) {
	sc, err := orgActionsScope(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	p, err := s.listVariables(ctx, sc)
	if err != nil {
		return nil, err
	}
	return api.ListOrgVariables200JSONResponse(p), nil
}

func (s *Server) PutRepoVariable(ctx context.Context, req api.PutRepoVariableRequestObject) (api.PutRepoVariableResponseObject, error) {
	made, err := s.put(ctx, s.repoActionsScope(ctx), "variable", req.Name, req.Body.Value)
	if err != nil {
		return nil, err
	}
	if made {
		return api.PutRepoVariable201Response{}, nil
	}
	return api.PutRepoVariable204Response{}, nil
}

func (s *Server) PutOrgVariable(ctx context.Context, req api.PutOrgVariableRequestObject) (api.PutOrgVariableResponseObject, error) {
	sc, err := orgActionsScope(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	made, err := s.put(ctx, sc, "variable", req.Name, req.Body.Value)
	if err != nil {
		return nil, err
	}
	if made {
		return api.PutOrgVariable201Response{}, nil
	}
	return api.PutOrgVariable204Response{}, nil
}

func (s *Server) DeleteRepoVariable(ctx context.Context, req api.DeleteRepoVariableRequestObject) (api.DeleteRepoVariableResponseObject, error) {
	if err := s.remove(ctx, s.repoActionsScope(ctx), "variable", req.Name); err != nil {
		return nil, err
	}
	return api.DeleteRepoVariable204Response{}, nil
}

func (s *Server) DeleteOrgVariable(ctx context.Context, req api.DeleteOrgVariableRequestObject) (api.DeleteOrgVariableResponseObject, error) {
	sc, err := orgActionsScope(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if err := s.remove(ctx, sc, "variable", req.Name); err != nil {
		return nil, err
	}
	return api.DeleteOrgVariable204Response{}, nil
}

// nameSteps names a job's steps from its workflow (00263): the runner
// reports them by their place in the job, with no names.
func nameSteps(steps []api.WorkflowStep, names []string) {
	for k := range steps {
		if id := steps[k].Id; id >= 0 && int(id) < len(names) && names[id] != "" {
			steps[k].Name = names[id]
		}
	}
}
