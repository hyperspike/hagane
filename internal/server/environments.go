package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/rules"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Protected environments and deployment approvals (00125). The store's
// hagane_* functions check who may do what; here are the shapes and the
// messages.

func (s *Server) repoUUID(ctx context.Context) uuid.UUID { return uuid.MustParse(s.repoFrom(ctx).ID) }

func environmentAPI(r db.EnvironmentsRow) api.Environment {
	out := api.Environment{Name: r.Name, PreventSelfReview: r.PreventSelfReview, RefPatterns: orEmpty(r.RefPatterns),
		Reviewers: []api.EnvironmentReviewer{}, WaitTimer: int(r.WaitTimer), ProtectionRules: []api.EnvironmentProtectionRule{},
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
	_ = json.Unmarshal(r.Reviewers, &out.Reviewers)
	_ = json.Unmarshal(r.ProtectionRules, &out.ProtectionRules)
	out.Protected = len(out.Reviewers) > 0 || out.WaitTimer > 0 || len(out.ProtectionRules) > 0
	return out
}

func (s *Server) environment(ctx context.Context, name string) (api.Environment, error) {
	rows, err := q(ctx).Environments(ctx, db.EnvironmentsParams{Repo: s.repoUUID(ctx), Environment: name})
	if err != nil {
		return api.Environment{}, internalError(err)
	}
	if len(rows) == 0 {
		return api.Environment{}, problem(http.StatusNotFound, "not_found", "The repo has no environment "+name+".")
	}
	return environmentAPI(rows[0]), nil
}

func (s *Server) ListRepoEnvironments(ctx context.Context, _ api.ListRepoEnvironmentsRequestObject) (api.ListRepoEnvironmentsResponseObject, error) {
	rows, err := q(ctx).Environments(ctx, db.EnvironmentsParams{Repo: s.repoUUID(ctx)})
	if err != nil {
		return nil, internalError(err)
	}
	page := api.EnvironmentPage{Items: []api.Environment{}}
	for _, r := range rows {
		page.Items = append(page.Items, environmentAPI(r))
	}
	return api.ListRepoEnvironments200JSONResponse(page), nil
}

func (s *Server) GetRepoEnvironment(ctx context.Context, req api.GetRepoEnvironmentRequestObject) (api.GetRepoEnvironmentResponseObject, error) {
	e, err := s.environment(ctx, req.Environment)
	if err != nil {
		return nil, err
	}
	return api.GetRepoEnvironment200JSONResponse(e), nil
}

// environmentName is a name an environment can have, as the store and
// the workflow parser take them.
func environmentName(n string) (string, error) {
	n = strings.TrimSpace(n)
	if n == "" || len(n) > 255 || strings.HasPrefix(n, "/") || strings.ContainsAny(n, ",\\") ||
		strings.ContainsFunc(n, func(r rune) bool { return r < 0x20 || r == 0x7f }) || !utf8.ValidString(n) {
		return "", invalid("environment", "an environment's name has at most 255 characters, none a comma, backslash or control character, and doesn't start with /")
	}
	return n, nil
}

func (s *Server) PutRepoEnvironment(ctx context.Context, req api.PutRepoEnvironmentRequestObject) (api.PutRepoEnvironmentResponseObject, error) {
	name, err := environmentName(req.Environment)
	if err != nil {
		return nil, err
	}
	b := req.Body
	users, teams := []string{}, []string{}
	for _, r := range b.Reviewers {
		switch r.Kind {
		case api.EnvironmentReviewerUser:
			users = append(users, r.Name)
		case api.EnvironmentReviewerTeam:
			teams = append(teams, r.Name)
		default:
			return nil, invalid("reviewers", "a reviewer is a user or a team")
		}
	}
	bots, timeouts := []string{}, []int32{}
	for _, r := range b.ProtectionRules {
		if slices.ContainsFunc(bots, func(b string) bool { return strings.EqualFold(b, r.Bot) }) {
			return nil, invalid("protection_rules", "a bot is one rule: "+r.Bot+" is twice")
		}
		t := r.TimeoutMinutes
		if t == 0 {
			t = 30
		}
		bots, timeouts = append(bots, r.Bot), append(timeouts, int32(t))
	}
	for _, p := range b.RefPatterns {
		if !rules.ValidPattern(p) || p == "~ALL" {
			return nil, invalid("ref_patterns", fmt.Sprintf("%q isn't a pattern: a glob, or ~DEFAULT_BRANCH", p))
		}
	}
	var was *api.Environment
	if e, err := s.environment(ctx, name); err == nil {
		was = &e
	}
	res, err := q(ctx).PutEnvironment(ctx, db.PutEnvironmentParams{Repo: s.repoUUID(ctx), Environment: name,
		PreventSelfReview: b.PreventSelfReview, RefPatterns: orEmpty(b.RefPatterns), Users: users, Teams: teams,
		WaitTimer: int32(b.WaitTimer), Bots: bots, Timeouts: timeouts, Now: s.now()}) // #nosec G115 -- wait_timer is 0 to 43200, the spec's bounds
	if err != nil {
		return nil, internalError(err)
	}
	switch p := res.Problem; {
	case p == "forbidden":
		return nil, problem(http.StatusForbidden, "forbidden", "Only the repo's admins change its environments.")
	case strings.HasPrefix(p, "user:"):
		return nil, invalid("reviewers", "a reviewer must be a person who can read the repo: "+strings.TrimPrefix(p, "user:")+" isn't")
	case strings.HasPrefix(p, "team:"):
		return nil, invalid("reviewers", "the repo's org has no team "+strings.TrimPrefix(p, "team:"))
	case strings.HasPrefix(p, "bot:"):
		return nil, invalid("protection_rules", "a protection rule is a bot of the repo's org or enterprise who can read the repo: "+
			strings.TrimPrefix(p, "bot:")+" isn't")
	case p != "":
		return nil, internalError(errors.New("put environment: " + p))
	}
	e, err := s.environment(ctx, name)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "environment:"+s.repoFrom(ctx).ID+"/"+e.Name, map[string]any{"environment": e}
	if was != nil {
		st.detail["was"] = *was
	}
	if res.Made {
		return api.PutRepoEnvironment201JSONResponse(e), nil
	}
	return api.PutRepoEnvironment200JSONResponse(e), nil
}

func (s *Server) DeleteRepoEnvironment(ctx context.Context, req api.DeleteRepoEnvironmentRequestObject) (api.DeleteRepoEnvironmentResponseObject, error) {
	p, err := q(ctx).DeleteEnvironment(ctx, db.DeleteEnvironmentParams{Repo: s.repoUUID(ctx), Environment: req.Environment, Now: s.now()})
	switch {
	case err != nil:
		return nil, internalError(err)
	case p == "forbidden":
		return nil, problem(http.StatusForbidden, "forbidden", "Only the repo's admins remove its environments.")
	case p == "not_found":
		return nil, problem(http.StatusNotFound, "not_found", "The repo has no environment "+req.Environment+".")
	case p != "":
		return nil, internalError(errors.New("delete environment: " + p))
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "environment:"+s.repoFrom(ctx).ID+"/"+req.Environment, map[string]any{"environment": req.Environment}
	return api.DeleteRepoEnvironment204Response{}, nil
}

// --- an environment's secrets and variables ---

func (s *Server) environmentInputs(ctx context.Context, env, kind string) ([]db.EnvironmentInputsRow, error) {
	rid := s.repoUUID(ctx)
	id, err := q(ctx).EnvironmentID(ctx, db.EnvironmentIDParams{Repo: rid, Environment: env})
	if err != nil {
		return nil, internalError(err)
	}
	if id == nilID {
		return nil, problem(http.StatusNotFound, "not_found", "The repo has no environment "+env+".")
	}
	rows, err := q(ctx).EnvironmentInputs(ctx, db.EnvironmentInputsParams{Repo: rid, Environment: env, Kind: kind})
	if err != nil {
		return nil, internalError(err)
	}
	return rows, nil
}

func (s *Server) ListRepoEnvironmentSecrets(ctx context.Context, req api.ListRepoEnvironmentSecretsRequestObject) (api.ListRepoEnvironmentSecretsResponseObject, error) {
	rows, err := s.environmentInputs(ctx, req.Environment, "secret")
	if err != nil {
		return nil, err
	}
	page := api.ActionsSecretPage{Items: []api.ActionsSecret{}}
	for _, r := range rows {
		page.Items = append(page.Items, api.ActionsSecret{Name: r.Name, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt})
	}
	return api.ListRepoEnvironmentSecrets200JSONResponse(page), nil
}

func (s *Server) ListRepoEnvironmentVariables(ctx context.Context, req api.ListRepoEnvironmentVariablesRequestObject) (api.ListRepoEnvironmentVariablesResponseObject, error) {
	rows, err := s.environmentInputs(ctx, req.Environment, "variable")
	if err != nil {
		return nil, err
	}
	page := api.ActionsVariablePage{Items: []api.ActionsVariable{}}
	for _, r := range rows {
		page.Items = append(page.Items, api.ActionsVariable{Name: r.Name, Value: r.Value, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt})
	}
	return api.ListRepoEnvironmentVariables200JSONResponse(page), nil
}

// putEnvironmentInput sets (value non-nil) or removes an environment's
// secret or variable: made, replaced or removed.
func (s *Server) putEnvironmentInput(ctx context.Context, env, kind, name string, value *string) (string, error) {
	n, err := actionsName(name)
	if err != nil {
		return "", err
	}
	rid := s.repoUUID(ctx)
	stored := value
	if value != nil {
		if !utf8.ValidString(*value) || strings.ContainsRune(*value, 0) {
			return "", invalid("value", "must be UTF-8 text")
		}
		if kind == "secret" {
			if *value == "" {
				return "", invalid("value", "can't be empty")
			}
			id, err := q(ctx).EnvironmentID(ctx, db.EnvironmentIDParams{Repo: rid, Environment: env})
			if err != nil {
				return "", internalError(err)
			}
			if id == nilID {
				return "", problem(http.StatusNotFound, "not_found", "The repo has no environment "+env+".")
			}
			sealed, err := s.seal.Seal(ctx, *value, actions.EnvironmentSecretAAD(id, n))
			if errors.Is(err, secrets.ErrNoStore) {
				return "", problem(http.StatusServiceUnavailable, "no_secret_store",
					"This server has no secret store to keep the secret in (HAGANE_BAO_ADDR).")
			}
			if err != nil {
				slog.ErrorContext(ctx, "secrets: seal an environment secret", "err", err)
				return "", problem(http.StatusServiceUnavailable, "secret_store_unavailable", "The secret store didn't answer. Try again.")
			}
			stored = &sealed
		}
	}
	res, err := q(ctx).PutEnvironmentInput(ctx, db.PutEnvironmentInputParams{Repo: rid, Environment: env, Kind: kind, Name: n,
		Value: stored, Now: s.now()})
	if err != nil {
		return "", internalError(err)
	}
	if res == "" {
		if value == nil {
			return "", notFound()
		}
		return "", problem(http.StatusNotFound, "not_found", "The repo has no environment "+env+".")
	}
	st := stateFrom(ctx)
	st.resource = fmt.Sprintf("environment_%s:%s/%s/%s", kind, rid, env, n)
	st.detail = map[string]any{"environment": env, "name": n}
	return res, nil
}

func (s *Server) PutRepoEnvironmentSecret(ctx context.Context, req api.PutRepoEnvironmentSecretRequestObject) (api.PutRepoEnvironmentSecretResponseObject, error) {
	res, err := s.putEnvironmentInput(ctx, req.Environment, "secret", req.Name, &req.Body.Value)
	if err != nil {
		return nil, err
	}
	if res == "made" {
		return api.PutRepoEnvironmentSecret201Response{}, nil
	}
	return api.PutRepoEnvironmentSecret204Response{}, nil
}

func (s *Server) DeleteRepoEnvironmentSecret(ctx context.Context, req api.DeleteRepoEnvironmentSecretRequestObject) (api.DeleteRepoEnvironmentSecretResponseObject, error) {
	if _, err := s.putEnvironmentInput(ctx, req.Environment, "secret", req.Name, nil); err != nil {
		return nil, err
	}
	return api.DeleteRepoEnvironmentSecret204Response{}, nil
}

func (s *Server) PutRepoEnvironmentVariable(ctx context.Context, req api.PutRepoEnvironmentVariableRequestObject) (api.PutRepoEnvironmentVariableResponseObject, error) {
	res, err := s.putEnvironmentInput(ctx, req.Environment, "variable", req.Name, &req.Body.Value)
	if err != nil {
		return nil, err
	}
	if res == "made" {
		return api.PutRepoEnvironmentVariable201Response{}, nil
	}
	return api.PutRepoEnvironmentVariable204Response{}, nil
}

func (s *Server) DeleteRepoEnvironmentVariable(ctx context.Context, req api.DeleteRepoEnvironmentVariableRequestObject) (api.DeleteRepoEnvironmentVariableResponseObject, error) {
	if _, err := s.putEnvironmentInput(ctx, req.Environment, "variable", req.Name, nil); err != nil {
		return nil, err
	}
	return api.DeleteRepoEnvironmentVariable204Response{}, nil
}

// --- deployments ---

func deploymentAPI(r db.DeploymentsRow) api.Deployment {
	out := api.Deployment{Id: r.ID, Environment: r.Environment, RunNumber: r.RunNumber, JobId: r.JobID, JobName: r.JobName,
		Ref: r.Ref, Sha: r.Sha, Url: r.Url, Creator: r.Creator, State: api.DeploymentState(r.State),
		Reason: api.DeploymentReason(r.Reason), Reviews: []api.DeploymentReview{}, Checks: []api.DeploymentCheck{},
		Task: r.Task, Description: r.Description, Payload: map[string]any{}, TransientEnvironment: r.Transient,
		ProductionEnvironment: r.Production, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
	if r.WaitUntil.After(time.Unix(0, 0)) {
		out.WaitUntil = r.WaitUntil
	}
	_ = json.Unmarshal(r.Payload, &out.Payload)
	_ = json.Unmarshal(r.Checks, &out.Checks)
	var reviews []struct {
		Reviewer  string    `json:"reviewer"`
		State     string    `json:"state"`
		Comment   string    `json:"comment"`
		CreatedAt time.Time `json:"created_at"`
	}
	_ = json.Unmarshal(r.Reviews, &reviews)
	for _, v := range reviews {
		out.Reviews = append(out.Reviews, api.DeploymentReview{Reviewer: v.Reviewer, State: api.DeploymentReviewState(v.State),
			Comment: v.Comment, CreatedAt: v.CreatedAt})
	}
	return out
}

func (s *Server) deployment(ctx context.Context, id int64) (api.Deployment, error) {
	rows, err := q(ctx).Deployments(ctx, db.DeploymentsParams{Repo: s.repoUUID(ctx), Deployment: id, Lim: 1})
	if err != nil {
		return api.Deployment{}, internalError(err)
	}
	if len(rows) == 0 {
		return api.Deployment{}, problem(http.StatusNotFound, "not_found", "The repo has no such deployment.")
	}
	return deploymentAPI(rows[0]), nil
}

func (s *Server) ListRepoDeployments(ctx context.Context, req api.ListRepoDeploymentsRequestObject) (api.ListRepoDeploymentsResponseObject, error) {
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
	rows, err := q(ctx).Deployments(ctx, db.DeploymentsParams{Repo: s.repoUUID(ctx), Environment: req.Params.Environment,
		Before: before, Lim: int32(n + 1)}) // #nosec G115 -- n is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	page := api.DeploymentPage{Items: []api.Deployment{}}
	for i, r := range rows {
		if i == n {
			page.NextCursor = encodeCursor(strconv.FormatInt(rows[i-1].ID, 10))
			break
		}
		page.Items = append(page.Items, deploymentAPI(r))
	}
	return api.ListRepoDeployments200JSONResponse(page), nil
}

func (s *Server) GetRepoDeployment(ctx context.Context, req api.GetRepoDeploymentRequestObject) (api.GetRepoDeploymentResponseObject, error) {
	d, err := s.deployment(ctx, req.DeploymentId)
	if err != nil {
		return nil, err
	}
	return api.GetRepoDeployment200JSONResponse(d), nil
}

func (s *Server) ReviewRepoDeployment(ctx context.Context, req api.ReviewRepoDeploymentRequestObject) (api.ReviewRepoDeploymentResponseObject, error) {
	approve := req.Body.State == api.ReviewApprove
	p, err := q(ctx).ReviewDeployment(ctx, db.ReviewDeploymentParams{Repo: s.repoUUID(ctx), Deployment: req.DeploymentId,
		Approve: approve, Comment: req.Body.Comment, Now: s.now()})
	switch {
	case err != nil:
		return nil, internalError(err)
	case p == "not_found":
		return nil, problem(http.StatusNotFound, "not_found", "The repo has no such deployment.")
	case p == "not_waiting":
		return nil, problem(http.StatusConflict, "not_waiting", "The deployment isn't waiting for a review.")
	case p == "not_a_person":
		return nil, problem(http.StatusForbidden, "not_a_person", "Only a person reviews deployments.")
	case p == "not_a_reviewer":
		return nil, problem(http.StatusForbidden, "not_a_reviewer", "You aren't one of the environment's reviewers.")
	case p == "self_review":
		return nil, problem(http.StatusForbidden, "self_review", "The environment doesn't let whoever started a run approve its deployments.")
	case p == "approved":
		return nil, problem(http.StatusConflict, "approved", "The deployment is approved already, and waits for its environment's timer or protection rules.")
	case p != "":
		return nil, internalError(errors.New("review deployment: " + p))
	}
	d, err := s.deployment(ctx, req.DeploymentId)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource = fmt.Sprintf("deployment:%s/%d", s.repoFrom(ctx).ID, d.Id)
	st.detail = map[string]any{"environment": d.Environment, "state": req.Body.State, "comment": req.Body.Comment,
		"run_number": d.RunNumber, "job": d.JobName, "ref": d.Ref, "sha": d.Sha}
	return api.ReviewRepoDeployment200JSONResponse(d), nil
}
