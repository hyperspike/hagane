package actions

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/agentmodels"
	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/store/db"
)

// OIDC for Actions (docs/design/s4-actions.md §5.3): a job whose
// permissions: grant id-token: write, in a run that may write (trusted,
// default), asks for a token a cloud's trust policy accepts:
//
//	GET /api/actions/_apis/pipelines/workflows/{run}/idtoken?api-version=2.0&audience=...
//	Authorization: Bearer <the job token>
//
// The token is signed by the Actions issuer, <url>/api/actions, RS256,
// whose discovery and JWKS are under that path too. Its claims are
// GitHub's, so the policies written for GitHub's tokens read them.

// OIDCPath is the issuer's path under Hagane's URL.
const OIDCPath = Prefix

// OIDCTTL is how long a token lasts.
const OIDCTTL = 10 * time.Minute

// OIDCClaims are the claims the Actions issuer's tokens carry, beyond the
// registered ones.
var OIDCClaims = []string{"repository", "repository_owner", "repository_id", "repository_owner_id", "repository_visibility",
	"ref", "ref_type", "sha", "workflow", "workflow_ref", "workflow_sha", "job_workflow_ref", "job_workflow_sha", "run_id",
	"run_number", "run_attempt", "actor", "actor_id", "event_name", "runner_environment", "environment",
	"hagane_agent", "hagane_task", "hagane_models", "hagane_model_regex"}

// NewOIDCIssuer is the Actions issuer, for Hagane at url: keys (RS256)
// in Transit, or signing_keys's 'actions' in development (keys nil).
func NewOIDCIssuer(pool *pgxpool.Pool, url string, keys issuer.Keyring, now func() time.Time) *issuer.Issuer {
	if keys == nil {
		keys = issuer.NewDBKeysFor(pool, now, issuer.PurposeActions, jose.RS256)
	}
	return issuer.New(pool, issuer.Options{URL: strings.TrimSuffix(url, "/") + OIDCPath, Keys: keys, Alg: jose.RS256, Now: now,
		Claims: OIDCClaims})
}

// idTokenURL is where task (of run) asks for tokens.
func (s *Service) idTokenURL(run int64) string {
	return s.url + Prefix + "/_apis/pipelines/workflows/" + strconv.FormatInt(run, 10) + "/idtoken?api-version=2.0"
}

func (s *Service) idToken(w http.ResponseWriter, r *http.Request) {
	fail := func(code int, msg string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": msg})
	}
	if s.oidc == nil {
		fail(http.StatusNotFound, "this server issues no OIDC tokens")
		return
	}
	run, err := strconv.ParseInt(r.PathValue("run"), 10, 64)
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if err != nil || !ok || !strings.HasPrefix(tok, JobTokenPrefix) {
		fail(http.StatusUnauthorized, "a job token is required")
		return
	}
	aud := r.URL.Query().Get("audience")
	if aud == "" {
		aud = s.url
	}
	if len(aud) > 256 || strings.ContainsFunc(aud, func(c rune) bool { return !unicode.IsPrint(c) || c == ' ' }) {
		fail(http.StatusBadRequest, "not an audience")
		return
	}
	ctx := r.Context()
	rows, err := s.q().ActionsOIDC(ctx, db.ActionsOIDCParams{Secret: Hash(tok), Run: run, Audience: aud, Now: s.now()})
	if err != nil {
		slog.ErrorContext(ctx, "actions: an OIDC token's claims", "err", err)
		fail(http.StatusInternalServerError, "internal error")
		return
	}
	if len(rows) == 0 {
		// Not a running job's token, not this run's, or a job that may
		// not have one (no id-token: write, or a run that isn't trusted).
		fail(http.StatusForbidden, "this job may not have an OIDC token")
		return
	}
	c := rows[0]
	claims := oidcClaims(c)
	if c.Trust == "agent" {
		// An agent task's job: which task, and the models it may use, for a
		// model gateway to enforce (docs/design/agent-models.md).
		if err := s.agentTaskClaims(ctx, c.RunID, claims); err != nil {
			slog.ErrorContext(ctx, "actions: an agent task's OIDC claims", "err", err)
			fail(http.StatusInternalServerError, "internal error")
			return
		}
	}
	signed, _, err := s.oidc.Sign(ctx, issuer.Token{Subject: c.Sub, Audience: aud, TTL: OIDCTTL, Claims: claims})
	if err != nil {
		slog.ErrorContext(ctx, "actions: signing an OIDC token", "err", err)
		fail(http.StatusServiceUnavailable, "the token couldn't be signed; try again")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{"count": 1, "value": signed})
}

// oidcClaims are c's GitHub-shaped claims.
func oidcClaims(c db.ActionsOIDCRow) map[string]any {
	refType := "branch"
	if strings.HasPrefix(c.Ref, "refs/tags/") {
		refType = "tag"
	}
	if strings.HasPrefix(c.Ref, "refs/pull/") {
		refType = ""
	}
	// The workflow's ref is where it was read from: the run's ref, or
	// the default branch for runs that read it there.
	wfRef := c.Ref
	if c.Trust == "default" || c.Trust == "agent" {
		wfRef = "refs/heads/" + c.DefaultBranch
	}
	jwr := c.Repository + "/" + c.WorkflowPath + "@" + wfRef
	if !strings.HasPrefix(c.WorkflowPath, ".") {
		jwr = c.WorkflowPath // a required workflow's key: OWNER/REPO/PATH@REF, its own repo's
	}
	out := map[string]any{
		"repository": c.Repository, "repository_owner": c.RepositoryOwner,
		"repository_id": c.RepositoryID.String(), "repository_owner_id": c.RepositoryOwnerID.String(),
		"repository_visibility": c.RepositoryVisibility,
		"ref":                   c.Ref, "sha": c.Sha,
		"workflow": c.Workflow, "workflow_ref": jwr, "workflow_sha": c.SourceSha,
		"job_workflow_ref": jwr, "job_workflow_sha": c.SourceSha,
		"run_id": strconv.FormatInt(c.RunID, 10), "run_number": strconv.FormatInt(c.RunNumber, 10),
		"run_attempt": strconv.Itoa(int(c.RunAttempt)),
		"actor":       c.Actor, "event_name": c.EventName, "runner_environment": "self-hosted",
	}
	if c.JobWorkflowRef != "" { // a called workflow's job
		out["job_workflow_ref"], out["job_workflow_sha"] = c.JobWorkflowRef, c.JobWorkflowSha
	}
	if refType != "" {
		out["ref_type"] = refType
	}
	if c.Environment != "" { // an approved deployment's job
		out["environment"] = c.Environment
	}
	if c.ActorID != uuid.Nil {
		out["actor_id"] = c.ActorID.String()
	}
	return out
}

// taskIDToken adds what asking for a token takes to a task's context,
// when it may: both runners' keys for the URL and the job token.
func (s *Service) taskIDToken(ctx context.Context, r runner, task, run int64, token string, gh map[string]any) error {
	if s.oidc == nil {
		return nil
	}
	ok, err := s.q().TaskIDToken(ctx, db.TaskIDTokenParams{Runner: r.ID, Task: task})
	if err != nil || !ok {
		return err
	}
	u := s.idTokenURL(run)
	gh["actions_id_token_request_url"], gh["actions_id_token_request_token"] = u, token
	gh["forgejo_actions_id_token_request_url"], gh["forgejo_actions_id_token_request_token"] = u, token
	return nil
}

// agentTaskClaims adds run's agent task to an OIDC token's claims, when
// the run is a task's: hagane_agent (its login), hagane_task (its number
// in the repo), hagane_models (its allowlist, [*/*] for every model) and
// hagane_model_regex (the same, for CEL's matches() on the model a
// gateway is asked for).
func (s *Service) agentTaskClaims(ctx context.Context, run int64, claims map[string]any) error {
	rows, err := s.q().AgentTaskRunModels(ctx, run)
	if err != nil || len(rows) == 0 {
		return err
	}
	list := allowlist(rows[0])
	claims["hagane_agent"] = rows[0].Agent
	claims["hagane_task"] = strconv.FormatInt(rows[0].Number, 10)
	claims["hagane_models"] = agentmodels.Claim(list)
	claims["hagane_model_regex"] = agentmodels.Regex(list)
	return nil
}

// allowlist is a task's list as agentmodels takes it: nil for every model.
func allowlist(r db.AgentTaskRunModelsRow) []string {
	if !r.Restricted {
		return nil
	}
	if r.Models == nil {
		return []string{}
	}
	return r.Models
}
