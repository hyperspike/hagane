package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Deployments from outside tools, their statuses, and protection rules'
// answers (00284, docs/design/deployments.md). The store's functions check
// who may; here are GitHub's shapes and the messages.

// maxDeploymentPayload is the most a deployment's payload holds, as JSON.
const maxDeploymentPayload = 65536

// deploymentPayload is p, an object or a string holding one in JSON, as
// JSON; "{}" for none.
func deploymentPayload(p any) ([]byte, error) {
	bad := invalid("payload", "a payload is an object, or a string holding one in JSON, of at most 64 KiB")
	switch v := p.(type) {
	case nil:
		return []byte("{}"), nil
	case string:
		if strings.TrimSpace(v) == "" {
			return []byte("{}"), nil
		}
		var o map[string]any
		if json.Unmarshal([]byte(v), &o) != nil || o == nil || len(v) > maxDeploymentPayload {
			return nil, bad
		}
		return []byte(v), nil
	case map[string]any:
		b, err := json.Marshal(v)
		if err != nil || len(b) > maxDeploymentPayload {
			return nil, bad
		}
		return b, nil
	}
	return nil, bad
}

// deploymentRef is ref (a branch or tag, by name or in full, or a commit
// id) as the deployment keeps it, a full ref or the commit, and its commit.
func (s *Server) deploymentRef(ctx context.Context, ref string) (string, string, error) {
	if commitID.MatchString(ref) {
		r := s.repoFrom(ctx)
		sha, ok, err := s.git.ResolveCommit(ctx, r.key(), ref)
		if err != nil {
			return "", "", gitError(err)
		}
		if ok {
			return sha, sha, nil
		}
	}
	return s.resolveRef(ctx, ref)
}

func (s *Server) CreateRepoDeployment(ctx context.Context, req api.CreateRepoDeploymentRequestObject) (api.CreateRepoDeploymentResponseObject, error) {
	b := req.Body
	env := b.Environment
	if env == "" {
		env = "production"
	}
	env, err := environmentName(env)
	if err != nil {
		return nil, err
	}
	payload, err := deploymentPayload(b.Payload)
	if err != nil {
		return nil, err
	}
	task := b.Task
	if task == "" {
		task = "deploy"
	}
	production := strings.EqualFold(env, "production")
	if b.ProductionEnvironment != nil {
		production = *b.ProductionEnvironment
	}
	ref, sha, err := s.deploymentRef(ctx, b.Ref)
	if err != nil {
		return nil, err
	}
	res, err := q(ctx).CreateDeployment(ctx, db.CreateDeploymentParams{Repo: s.repoUUID(ctx), Environment: env, Ref: ref, Sha: sha,
		Task: task, Description: b.Description, Payload: payload, Transient: b.TransientEnvironment, Production: production, Now: s.now()})
	switch {
	case err != nil:
		return nil, internalError(err)
	case res.Problem == "forbidden":
		return nil, problem(http.StatusForbidden, "forbidden", "You can't make the repo's deployments.")
	case res.Problem == "ref":
		return nil, problem(http.StatusUnprocessableEntity, "ref_not_allowed",
			"The environment "+env+" doesn't take deployments from "+ref+". Its deployment refs are in its settings; a commit id matches none.")
	case res.Problem != "":
		return nil, internalError(errors.New("create deployment: " + res.Problem))
	}
	d, err := s.deployment(ctx, res.ID)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource = fmt.Sprintf("deployment:%s/%d", s.repoFrom(ctx).ID, d.Id)
	st.detail = map[string]any{"environment": d.Environment, "ref": d.Ref, "sha": d.Sha, "task": d.Task, "state": d.State}
	return api.CreateRepoDeployment201JSONResponse(d), nil
}

func (s *Server) ListRepoDeploymentStatuses(ctx context.Context, req api.ListRepoDeploymentStatusesRequestObject) (api.ListRepoDeploymentStatusesResponseObject, error) {
	if _, err := s.deployment(ctx, req.DeploymentId); err != nil {
		return nil, err
	}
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
	rows, err := q(ctx).DeploymentStatuses(ctx, db.DeploymentStatusesParams{Repo: s.repoUUID(ctx), Deployment: req.DeploymentId,
		Before: before, Lim: int32(n + 1)}) // #nosec G115 -- n is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	page := api.DeploymentStatusPage{Items: []api.DeploymentStatus{}}
	for i, r := range rows {
		if i == n {
			page.NextCursor = encodeCursor(strconv.FormatInt(rows[i-1].ID, 10))
			break
		}
		page.Items = append(page.Items, deploymentStatusAPI(r))
	}
	return api.ListRepoDeploymentStatuses200JSONResponse(page), nil
}

func deploymentStatusAPI(r db.DeploymentStatusesRow) api.DeploymentStatus {
	return api.DeploymentStatus{Id: r.ID, State: api.DeploymentStatusState(r.State), Description: r.Description, LogUrl: r.LogUrl,
		EnvironmentUrl: r.EnvironmentUrl, Creator: r.Creator, CreatedAt: r.CreatedAt}
}

func (s *Server) CreateRepoDeploymentStatus(ctx context.Context, req api.CreateRepoDeploymentStatusRequestObject) (api.CreateRepoDeploymentStatusResponseObject, error) {
	b := req.Body
	d, err := s.deployment(ctx, req.DeploymentId)
	if err != nil {
		return nil, err
	}
	if b.Environment != "" && !strings.EqualFold(b.Environment, d.Environment) {
		return nil, invalid("environment", "the deployment is to "+d.Environment+": a status can't move it")
	}
	logURL := b.LogUrl
	if logURL == "" {
		logURL = b.TargetUrl
	}
	auto := b.AutoInactive == nil || *b.AutoInactive
	res, err := q(ctx).CreateDeploymentStatus(ctx, db.CreateDeploymentStatusParams{Repo: s.repoUUID(ctx), Deployment: d.Id,
		State: string(b.State), Description: b.Description, LogUrl: logURL, EnvironmentUrl: b.EnvironmentUrl, AutoInactive: auto,
		Now: s.now()})
	switch {
	case err != nil:
		return nil, internalError(err)
	case res.Problem == "not_found":
		return nil, problem(http.StatusNotFound, "not_found", "The repo has no such deployment.")
	case res.Problem == "forbidden":
		return nil, problem(http.StatusForbidden, "forbidden", "You can't report on the repo's deployments.")
	case res.Problem == "job":
		return nil, problem(http.StatusConflict, "job_deployment", "A job's deployment's statuses are its job's.")
	case res.Problem == "not_approved":
		return nil, problem(http.StatusConflict, "not_approved",
			"The deployment is "+string(d.State)+": it takes statuses once its environment's protection approves it.")
	case res.Problem != "":
		return nil, internalError(errors.New("create deployment status: " + res.Problem))
	}
	rows, err := q(ctx).DeploymentStatuses(ctx, db.DeploymentStatusesParams{Repo: s.repoUUID(ctx), Deployment: d.Id,
		Before: res.ID + 1, Lim: 1})
	if err != nil {
		return nil, internalError(err)
	}
	if len(rows) == 0 {
		return nil, internalError(errors.New("create deployment status: it's gone"))
	}
	out := deploymentStatusAPI(rows[0])
	st := stateFrom(ctx)
	st.resource = fmt.Sprintf("deployment:%s/%d", s.repoFrom(ctx).ID, d.Id)
	st.detail = map[string]any{"environment": d.Environment, "status_id": out.Id, "state": out.State, "description": out.Description,
		"log_url": out.LogUrl, "environment_url": out.EnvironmentUrl}
	return api.CreateRepoDeploymentStatus201JSONResponse(out), nil
}

func (s *Server) AnswerDeploymentProtectionRule(ctx context.Context, req api.AnswerDeploymentProtectionRuleRequestObject) (api.AnswerDeploymentProtectionRuleResponseObject, error) {
	b := req.Body
	d, err := s.deployment(ctx, req.DeploymentId)
	if err != nil {
		return nil, err
	}
	if b.EnvironmentName != "" && !strings.EqualFold(b.EnvironmentName, d.Environment) {
		return nil, invalid("environment_name", "the deployment is to "+d.Environment)
	}
	approve := b.State == api.ProtectionRuleApprove
	p, err := q(ctx).AnswerDeploymentRule(ctx, db.AnswerDeploymentRuleParams{Repo: s.repoUUID(ctx), Deployment: d.Id, Approve: approve,
		Comment: b.Comment, Now: s.now()})
	switch {
	case err != nil:
		return nil, internalError(err)
	case p == "not_found":
		return nil, problem(http.StatusNotFound, "not_found", "The repo has no such deployment.")
	case p == "not_a_rule":
		return nil, problem(http.StatusForbidden, "not_a_rule", "None of the environment's protection rules asked you about this deployment.")
	case p == "not_waiting":
		return nil, problem(http.StatusConflict, "not_waiting", "The deployment, or your rule's check of it, no longer waits for an answer.")
	case p != "":
		return nil, internalError(errors.New("answer protection rule: " + p))
	}
	if d, err = s.deployment(ctx, d.Id); err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource = fmt.Sprintf("deployment:%s/%d", s.repoFrom(ctx).ID, d.Id)
	st.detail = map[string]any{"environment": d.Environment, "state": b.State, "comment": b.Comment, "deployment_state": d.State,
		"ref": d.Ref, "sha": d.Sha}
	if d.RunNumber != 0 {
		st.detail["run_number"], st.detail["job"] = d.RunNumber, d.JobName
	}
	return api.AnswerDeploymentProtectionRule200JSONResponse(d), nil
}
