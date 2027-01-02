package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/agentmodels"
	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Agent tasks, T1 (00152, docs/design/agent-tasks.md). The store's
// hagane_*_agent_task functions decide who may do what; here are the
// shapes and the messages.

// agentTaskTokenMax is the longest a claimed task's token lives.
const agentTaskTokenMax = 8 * time.Hour

func agentTaskAPI(r db.AgentTasksRow) api.AgentTask {
	t := api.AgentTask{Id: r.ID, Number: r.Number, Agent: r.Agent, RequestedBy: r.RequestedBy, Source: api.AgentTaskSource(r.Source),
		Issue: r.IssueNumber, Prompt: r.Prompt, Parent: r.ParentNumber, Base: r.Base, Branch: r.Branch, PullRequest: r.PullNumber,
		Runner: api.AgentTaskRunner(r.Runner), State: api.AgentTaskState(r.State), Reason: r.Reason, CreatedAt: r.CreatedAt,
		ConversationId: r.ConversationID}
	if r.StartedAt.Unix() != 0 {
		t.StartedAt = r.StartedAt
	}
	if r.FinishedAt.Unix() != 0 {
		t.FinishedAt = r.FinishedAt
	}
	if r.SeesCost {
		t.MaxCost, t.Cost = r.MaxCost, r.Cost
		t.Usage = []api.AgentTaskUsage{}
		_ = json.Unmarshal(r.Usage, &t.Usage)
	}
	return t
}

func (s *Server) agentTask(ctx context.Context, n int64) (api.AgentTask, error) {
	rows, err := q(ctx).AgentTasks(ctx, db.AgentTasksParams{Repo: s.repoUUID(ctx), Number: n, Lim: 1})
	if err != nil {
		return api.AgentTask{}, internalError(err)
	}
	if len(rows) == 0 {
		return api.AgentTask{}, problem(http.StatusNotFound, "not_found", "The repo has no agent task "+strconv.FormatInt(n, 10)+".")
	}
	return agentTaskAPI(rows[0]), nil
}

// auditTask names the task in the request's audit record.
func auditTask(ctx context.Context, t api.AgentTask, detail map[string]any) {
	st := stateFrom(ctx)
	st.resource = "agent_task:" + t.Id.String()
	if detail == nil {
		detail = map[string]any{}
	}
	detail["number"], detail["agent"] = t.Number, t.Agent
	st.detail = detail
}

// taskProblem is the response to a problem the store named.
func taskProblem(p string) error {
	switch p {
	case "not_found":
		return problem(http.StatusNotFound, "not_found", "The repo has no such agent task.")
	case "forbidden":
		return problem(http.StatusForbidden, "forbidden", "Only whoever asked for the task, the agent's human and the repo's maintainers cancel it.")
	case "not_yours":
		return problem(http.StatusForbidden, "forbidden", "Only the task's agent does this, and after claiming it, only with the task's token.")
	case "state":
		return problem(http.StatusConflict, "conflict", "The task isn't in a state this applies to.")
	case "actions_only":
		return problem(http.StatusConflict, "conflict", "The repo runs its agent tasks only on Actions (require_actions).")
	}
	return internalError(nil)
}

func (s *Server) ListRepoAgentTasks(ctx context.Context, req api.ListRepoAgentTasksRequestObject) (api.ListRepoAgentTasksResponseObject, error) {
	c, err := cursorOr(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	var before int64
	if c != "" {
		if before, err = strconv.ParseInt(c, 10, 64); err != nil {
			return nil, problem(http.StatusBadRequest, "invalid_cursor", "The cursor is not one this API issued.")
		}
	}
	n := limitOr(req.Params.Limit)
	rows, err := q(ctx).AgentTasks(ctx, db.AgentTasksParams{Repo: s.repoUUID(ctx), State: string(req.Params.State),
		Agent: req.Params.Agent, Issue: req.Params.Issue, Before: before, Lim: int32(n + 1)}) // #nosec G115 -- n is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	page := api.AgentTaskPage{Items: []api.AgentTask{}}
	for i, r := range rows {
		if i == n {
			page.NextCursor = encodeCursor(strconv.FormatInt(rows[i-1].Number, 10))
			break
		}
		page.Items = append(page.Items, agentTaskAPI(r))
	}
	return api.ListRepoAgentTasks200JSONResponse(page), nil
}

func (s *Server) GetRepoAgentTask(ctx context.Context, req api.GetRepoAgentTaskRequestObject) (api.GetRepoAgentTaskResponseObject, error) {
	t, err := s.agentTask(ctx, req.TaskNumber)
	if err != nil {
		return nil, err
	}
	return api.GetRepoAgentTask200JSONResponse(t), nil
}

func (s *Server) CreateRepoAgentTask(ctx context.Context, req api.CreateRepoAgentTaskRequestObject) (api.CreateRepoAgentTaskResponseObject, error) {
	b := req.Body
	if b.Issue == 0 && strings.TrimSpace(b.Prompt) == "" {
		return nil, tokenField("prompt", "A task needs an issue, a prompt, or both.")
	}
	res, err := q(ctx).CreateAgentTask(ctx, db.CreateAgentTaskParams{Repo: s.repoUUID(ctx), Agent: b.Agent, Issue: b.Issue,
		Prompt: b.Prompt, Base: b.Base, MaxCost: b.MaxCost, Source: "api", At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	switch res.Problem {
	case "":
	case "forbidden":
		return nil, problem(http.StatusForbidden, "forbidden", "You may not ask agents to do things in this repo.")
	case "not_a_person":
		return nil, problem(http.StatusForbidden, "forbidden", "Only people start agent tasks: not bots or agents.")
	case "agent":
		return nil, tokenField("agent", "The repo's org has no agent called "+b.Agent+".")
	case "agent_cannot_write":
		return nil, tokenField("agent", b.Agent+" may not push to this repo: give it a role here first.")
	case "issue":
		return nil, tokenField("issue", "The repo has no issue "+strconv.FormatInt(b.Issue, 10)+".")
	case "max_cost":
		return nil, tokenField("max_cost", "A task may cost at most $20 (20000000).")
	default:
		return nil, internalError(nil)
	}
	t, err := s.agentTask(ctx, res.Number)
	if err != nil {
		return nil, err
	}
	auditTask(ctx, t, map[string]any{"issue": t.Issue, "source": "api", "max_cost": t.MaxCost})
	// For Actions: a workflow on: agent_task runs it (00155).
	emit(ctx, "agent_task.queued", "repo.agenttasks.read", map[string]any{"task": t.Id.String(), "number": t.Number,
		"agent": t.Agent})
	return api.CreateRepoAgentTask201JSONResponse(t), nil
}

func (s *Server) CancelRepoAgentTask(ctx context.Context, req api.CancelRepoAgentTaskRequestObject) (api.CancelRepoAgentTaskResponseObject, error) {
	p, err := q(ctx).CancelAgentTask(ctx, db.CancelAgentTaskParams{Repo: s.repoUUID(ctx), Number: req.TaskNumber, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if p != "" {
		return nil, taskProblem(p)
	}
	t, err := s.agentTask(ctx, req.TaskNumber)
	if err != nil {
		return nil, err
	}
	auditTask(ctx, t, nil)
	return api.CancelRepoAgentTask200JSONResponse(t), nil
}

func (s *Server) ClaimRepoAgentTask(ctx context.Context, req api.ClaimRepoAgentTaskRequestObject) (api.ClaimRepoAgentTaskResponseObject, error) {
	life := agentTaskTokenMax
	if req.Body != nil && req.Body.ExpiresIn != 0 {
		life = time.Duration(req.Body.ExpiresIn) * time.Second
	}
	secret, err := newTokenSecret("agent")
	if err != nil {
		return nil, internalError(err)
	}
	now := s.now()
	res, err := q(ctx).ClaimAgentTask(ctx, db.ClaimAgentTaskParams{Repo: s.repoUUID(ctx), Number: req.TaskNumber,
		SecretHash: hashSecret(secret), ExpiresAt: now.Add(life), At: now})
	if err != nil {
		return nil, internalError(err)
	}
	if res.Problem != "" {
		return nil, taskProblem(res.Problem)
	}
	t, err := s.agentTask(ctx, req.TaskNumber)
	if err != nil {
		return nil, err
	}
	expires := res.TokenExpires
	auditTask(ctx, t, map[string]any{"token_id": res.Credential.String(), "expires_at": expires})
	return api.ClaimRepoAgentTask200JSONResponse(api.ClaimedAgentTask{Task: t, Token: secret, ExpiresAt: expires}), nil
}

func (s *Server) ReportRepoAgentTaskUsage(ctx context.Context, req api.ReportRepoAgentTaskUsageRequestObject) (api.ReportRepoAgentTaskUsageResponseObject, error) {
	b := req.Body
	// The allowlist matches the name normalised (00450); one that can't be
	// is refused where a list applies, and recorded as given either way.
	normal, _ := agentmodels.Normalise(b.Model)
	p, err := q(ctx).ReportAgentTaskUsage(ctx, db.ReportAgentTaskUsageParams{Repo: s.repoUUID(ctx), Number: req.TaskNumber,
		Model: b.Model, Normalised: normal, InputTokens: b.InputTokens, OutputTokens: b.OutputTokens, CachedTokens: b.CachedTokens, Cost: b.Cost, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if p != "" && p != "over" && p != "model" {
		return nil, taskProblem(p)
	}
	if p == "over" {
		metrics.AgentTaskBudgetEnded()
	}
	if p == "model" {
		metrics.AgentTaskModelRefused()
	}
	t, err := s.agentTask(ctx, req.TaskNumber)
	if err != nil {
		return nil, err
	}
	auditTask(ctx, t, map[string]any{"model": b.Model, "input_tokens": b.InputTokens, "output_tokens": b.OutputTokens,
		"cached_tokens": b.CachedTokens, "cost": b.Cost, "over_budget": p == "over", "normalised": normal, "model_refused": p == "model"})
	return api.ReportRepoAgentTaskUsage200JSONResponse(t), nil
}

func (s *Server) CompleteRepoAgentTask(ctx context.Context, req api.CompleteRepoAgentTaskRequestObject) (api.CompleteRepoAgentTaskResponseObject, error) {
	b := req.Body
	p, err := q(ctx).CompleteAgentTask(ctx, db.CompleteAgentTaskParams{Repo: s.repoUUID(ctx), Number: req.TaskNumber,
		Success: b.Success, Summary: strings.TrimSpace(b.Summary), At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if p != "" {
		return nil, taskProblem(p)
	}
	t, err := s.agentTask(ctx, req.TaskNumber)
	if err != nil {
		return nil, err
	}
	auditTask(ctx, t, map[string]any{"success": b.Success})
	return api.CompleteRepoAgentTask200JSONResponse(t), nil
}

// triggerAgentTask runs a queued task on Actions (00155): the first of the
// default branch's workflows with on: agent_task (narrowed by agents:) for
// its agent, as the agent, with agent trust. A task none takes stays
// queued, for its agent to claim.
func (s *Server) triggerAgentTask(ctx context.Context, svc *actions.Service, ev db.ActionsEventsRow) error {
	var p struct {
		Task uuid.UUID `json:"task"`
	}
	if err := json.Unmarshal(ev.Payload, &p); err != nil || p.Task == uuid.Nil {
		return nil
	}
	ctx = AsService(ctx)
	rows, err := s.store.Queries().AgentTaskForRun(ctx, p.Task)
	if err != nil || len(rows) == 0 {
		return err // no longer queued: claimed or cancelled
	}
	r := rows[0]
	key := RepoKey{ID: ev.RepoID.String(), GitdbID: ev.GitdbID}
	defaultTip := s.lazyTip(ctx, key, ev.DefaultBranch)
	tip, err := defaultTip()
	if err != nil {
		return err
	}
	if tip == "" {
		return s.noWorkflow(ctx, p.Task)
	}
	task := map[string]any{"number": r.Number, "agent": r.AgentLogin, "requested_by": r.RequestedBy, "prompt": r.Prompt,
		"base": r.Base, "branch": r.Branch}
	if r.IssueNumber != 0 {
		task["issue"] = r.IssueNumber
	}
	if r.Confidential {
		// Its issue is confidential: the agent reads the task (and the
		// issue) through the API with HAGANE_AGENT_TOKEN.
		task["confidential"] = true
	}
	var started int64
	ev.ActorID, ev.ActorKind = r.AgentID, "agent"
	t := trigger{event: "agent_task", ref: "refs/heads/" + ev.DefaultBranch, sha: tip, nonce: p.Task.String(),
		agent: r.AgentLogin, started: &started, payload: map[string]any{"agent_task": task}}
	fitPayload(t.payload)
	if err := s.triggerRuns(ctx, svc, ev, key, t, actions.Decision{Trust: "agent", Class: "agent", From: actions.FromDefault},
		defaultTip); err != nil {
		return err
	}
	if started == 0 {
		return s.noWorkflow(ctx, p.Task)
	}
	_, err = s.store.Queries().AgentTaskRunStarted(ctx, db.AgentTaskRunStartedParams{Task: p.Task, Run: started, At: s.now()})
	return err
}

// noWorkflow fails queued task id, which no workflow took, if its repo
// requires Actions (00170); otherwise it waits for its agent's claim.
func (s *Server) noWorkflow(ctx context.Context, id uuid.UUID) error {
	_, err := s.store.Queries().AgentTaskNoWorkflow(ctx, db.AgentTaskNoWorkflowParams{Task: id, At: s.now()})
	return err
}

// agentTaskSettings is the repo's label that starts tasks, its agent, and
// whether tasks must run on Actions.
func agentTaskSettings(ctx context.Context, repo uuid.UUID) (api.AgentTaskSettings, error) {
	req, review, onPush := false, "", false
	out := api.AgentTaskSettings{RequireActions: &req, ReviewAgent: &review, ReviewOnPush: &onPush}
	rows, err := q(ctx).AgentTaskSettings(ctx, repo)
	if err != nil {
		return out, internalError(err)
	}
	for _, r := range rows {
		out.Label, out.Agent, req, review, onPush = r.Label, r.DefaultAgent, r.RequireActions, r.ReviewAgent, r.ReviewOnPush
	}
	return out, nil
}

func (s *Server) GetAgentTaskSettings(ctx context.Context, _ api.GetAgentTaskSettingsRequestObject) (api.GetAgentTaskSettingsResponseObject, error) {
	out, err := agentTaskSettings(ctx, s.repoUUID(ctx))
	if err != nil {
		return nil, err
	}
	return api.GetAgentTaskSettings200JSONResponse(out), nil
}

func (s *Server) SetAgentTaskSettings(ctx context.Context, req api.SetAgentTaskSettingsRequestObject) (api.SetAgentTaskSettingsResponseObject, error) {
	label := strings.TrimSpace(req.Body.Label)
	if label != "" && strings.TrimSpace(req.Body.Agent) == "" {
		return nil, problem(http.StatusBadRequest, "invalid_request", "A label needs an agent to start.")
	}
	repo := s.repoUUID(ctx)
	p, err := q(ctx).SetAgentTaskSettings(ctx, db.SetAgentTaskSettingsParams{Repo: repo, Label: label, Agent: req.Body.Agent,
		RequireActions: req.Body.RequireActions, ReviewAgent: req.Body.ReviewAgent, ReviewOnPush: req.Body.ReviewOnPush})
	if err != nil {
		return nil, internalError(err)
	}
	switch p {
	case "":
	case "forbidden":
		return nil, problem(http.StatusForbidden, "forbidden", "Only the repo's maintainers choose this.")
	case "agent":
		return nil, problem(http.StatusBadRequest, "invalid_request", "The agent must be one of the org's agents.")
	case "agent_cannot_write":
		return nil, problem(http.StatusBadRequest, "invalid_request", "The agent must be able to push to the repo.")
	case "review_agent":
		return nil, problem(http.StatusBadRequest, "invalid_request", "The review agent must be one of the org's agents.")
	case "review_cannot_review":
		return nil, problem(http.StatusBadRequest, "invalid_request", "The review agent must be able to review the repo's pull requests.")
	case "review_on_push":
		return nil, invalid("review_on_push", "Reviewing new commits needs a review agent.")
	default:
		return nil, internalError(nil)
	}
	out, err := agentTaskSettings(ctx, repo)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource = "repo:" + repo.String()
	st.detail = map[string]any{"label": out.Label, "agent": out.Agent, "review_agent": *out.ReviewAgent, "review_on_push": *out.ReviewOnPush}
	return api.SetAgentTaskSettings200JSONResponse(out), nil
}

// agentBudgets is org's budgets and this month's spend; none is a 404,
// for one who may not read them.
func (s *Server) agentBudgets(ctx context.Context, org uuid.UUID) (api.AgentBudgets, error) {
	rows, err := q(ctx).AgentBudgets(ctx, db.AgentBudgetsParams{Org: org, At: s.now()})
	if err != nil {
		return api.AgentBudgets{}, internalError(err)
	}
	if len(rows) == 0 {
		return api.AgentBudgets{}, problem(http.StatusNotFound, "not_found", "No such org, or you may not see its agents' budgets.")
	}
	return api.AgentBudgets{MonthlyCost: rows[0].MonthlyCost, MaxRunning: int(rows[0].MaxRunning), Spent: rows[0].Spent}, nil
}

func (s *Server) GetAgentBudgets(ctx context.Context, req api.GetAgentBudgetsRequestObject) (api.GetAgentBudgetsResponseObject, error) {
	org, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	out, err := s.agentBudgets(ctx, org)
	if err != nil {
		return nil, err
	}
	return api.GetAgentBudgets200JSONResponse(out), nil
}

func (s *Server) SetAgentBudgets(ctx context.Context, req api.SetAgentBudgetsRequestObject) (api.SetAgentBudgetsResponseObject, error) {
	org, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	b := req.Body
	if b.MonthlyCost < 0 || b.MaxRunning < 1 || b.MaxRunning > 10000 {
		return nil, problem(http.StatusBadRequest, "invalid_request", "monthly_cost is 0 or more, and max_running 1 to 10000.")
	}
	p, err := q(ctx).SetAgentBudgets(ctx, db.SetAgentBudgetsParams{Org: org, MonthlyCost: b.MonthlyCost, MaxRunning: int32(b.MaxRunning), At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if p != "" {
		return nil, problem(http.StatusForbidden, "forbidden", "Only the org's owners set its agents' budgets.")
	}
	out, err := s.agentBudgets(ctx, org)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource = "org:" + org.String()
	st.detail = map[string]any{"monthly_cost": out.MonthlyCost, "max_running": out.MaxRunning}
	return api.SetAgentBudgets200JSONResponse(out), nil
}

func (s *Server) GetAgentUsage(ctx context.Context, req api.GetAgentUsageRequestObject) (api.GetAgentUsageResponseObject, error) {
	org, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	month := s.now().UTC()
	if req.Params.Month != "" {
		if month, err = time.Parse("2006-01", req.Params.Month); err != nil {
			return nil, problem(http.StatusBadRequest, "invalid_request", "month is YYYY-MM.")
		}
	}
	month = time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, time.UTC)
	// Whether they may read it at all: the budgets answer 404 if not.
	if _, err := s.agentBudgets(ctx, org); err != nil {
		return nil, err
	}
	rows, err := q(ctx).AgentUsage(ctx, db.AgentUsageParams{Org: org, Month: pgtype.Date{Time: month, Valid: true}})
	if err != nil {
		return nil, internalError(err)
	}
	out := api.AgentUsage{Month: month.Format("2006-01"), Items: []api.AgentUsageItem{}}
	for _, r := range rows {
		out.Cost += r.Cost
		out.Items = append(out.Items, api.AgentUsageItem{Agent: r.Agent, Cost: r.Cost, Tasks: r.Tasks})
	}
	return api.GetAgentUsage200JSONResponse(out), nil
}
