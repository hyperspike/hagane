package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/cache"
	"github.com/hyperspike/hagane/internal/store/db"
)

// The events that run the default branch's workflows without changing any
// code (s4-actions.md §3): issues, comments, other runs, and
// repository_dispatch. Their payloads are GitHub's, as far as they go.

// listensKind is which events a commit's workflows run on, so that an
// issue or a run in a repo with no workflow for it reads no files; this
// process keeps maxListens of them (Server.listens).
var listensKind = cache.JSON[map[string]bool]("listens", 1, 24*time.Hour)

const maxListens = 4096

func (s *Server) listensTo(ctx context.Context, key RepoKey, commit, event string) (bool, error) {
	on, err := s.listens.Get(ctx, fmt.Sprintf("%d:%s", key.GitdbID, commit), func(ctx context.Context) (map[string]bool, error) {
		wfs, err := s.readWorkflows(ctx, key, commit)
		if err != nil {
			return nil, err
		}
		return actions.Listens(wfs), nil
	})
	if err != nil {
		return false, err
	}
	return on[event], nil
}

// triggerDefault runs the default branch's workflows for t, at its tip.
func (s *Server) triggerDefault(ctx context.Context, svc *actions.Service, ev db.ActionsEventsRow, t trigger, who actions.Actor) error {
	key := RepoKey{ID: ev.RepoID.String(), GitdbID: ev.GitdbID}
	ctx = AsService(ctx)
	tip := s.lazyTip(ctx, key, ev.DefaultBranch)
	sha, err := tip()
	if err != nil || sha == "" {
		return err
	}
	if on, err := s.listensTo(ctx, key, sha, t.event); err != nil || !on {
		return err
	}
	t.ref, t.sha = "refs/heads/"+ev.DefaultBranch, sha
	fitPayload(t.payload)
	return s.triggerRuns(ctx, svc, ev, key, t, actions.Trust(t.event, false, who), tip)
}

// issueActions are the issues types that are also GitHub's.
var issueActions = map[string]bool{"opened": true, "edited": true, "closed": true, "reopened": true, "deleted": true,
	"labeled": true, "unlabeled": true, "assigned": true, "unassigned": true, "milestoned": true, "demilestoned": true,
	"locked": true, "unlocked": true}

// triggerIssue runs on: issues and on: issue_comment.
func (s *Server) triggerIssue(ctx context.Context, svc *actions.Service, ev db.ActionsEventsRow) error {
	family, action, _ := strings.Cut(ev.Type, ".")
	if family == "issue" && !issueActions[action] {
		return nil
	}
	raw, err := s.store.Queries().ActionsIssue(ctx, db.ActionsIssueParams{Enterprise: ev.EnterpriseID, Seq: ev.Seq})
	if err != nil {
		return err
	}
	var is map[string]any
	if err := json.Unmarshal(raw, &is); err != nil || is == nil {
		return err // confidential, a job's own doing, or a pull request's
	}
	var p struct {
		Comment *api.IssueComment
		Changes map[string]any
	}
	_ = json.Unmarshal(ev.Payload, &p)
	repo, err := s.actionsRepoURL(ctx, ev.RepoID)
	if err != nil {
		return err
	}
	kind := "issues"
	if pull, _ := is["is_pull"].(bool); pull {
		kind = "pulls"
	}
	delete(is, "is_pull")
	page := fmt.Sprintf("%s/%s/%v", repo, kind, is["number"])
	is["html_url"] = page
	if kind == "pulls" {
		is["pull_request"] = map[string]any{"html_url": page} // its presence is what says it's one
	}
	payload := map[string]any{"action": action, "issue": is}
	t := trigger{event: "issues", action: action, nonce: strconv.FormatInt(ev.Seq, 10), payload: payload}
	if family == "issue_comment" {
		if p.Comment == nil {
			return nil
		}
		t.event = "issue_comment"
		c := p.Comment
		payload["comment"] = map[string]any{"id": c.Id.String(), "body": c.Body, "user": map[string]any{"login": c.Author.Login},
			"created_at": c.CreatedAt, "updated_at": c.UpdatedAt, "html_url": page + "#comment-" + c.Id.String()}
	}
	switch action {
	case "labeled", "unlabeled":
		payload["label"] = p.Changes["label"]
	case "assigned", "unassigned":
		payload["assignee"] = map[string]any{"login": p.Changes["assignee"]}
	case "milestoned":
		payload["milestone"] = is["milestone"]
	case "edited":
		payload["changes"] = p.Changes
	}
	return s.triggerDefault(ctx, svc, ev, t, actions.Actor{Kind: ev.ActorKind})
}

// triggerWorkflowRun runs on: workflow_run for a run's change of status.
// It's for whoever that run was for; a run with agent trust triggers only
// agent runs. What started from a fork's pull request runs with the
// default branch's trust, as on GitHub: the workflow is the default
// branch's own, and reads the run's results as untrusted.
func (s *Server) triggerWorkflowRun(ctx context.Context, svc *actions.Service, ev db.ActionsEventsRow) error {
	var p struct {
		Action string
		Run    map[string]any `json:"workflow_run"`
	}
	if err := json.Unmarshal(ev.Payload, &p); err != nil || p.Run == nil {
		return nil
	}
	id, _ := p.Run["id"].(float64)
	rows, err := s.store.Queries().ActionsRunCause(ctx, db.ActionsRunCauseParams{Repo: ev.RepoID, Run: int64(id)})
	if err != nil || len(rows) == 0 {
		return err // the run is gone, or was for no one
	}
	cause := rows[0]
	if cause.Chain >= actions.MaxChain {
		return nil
	}
	ev.ActorID, ev.ActorKind = cause.ActorID, cause.ActorKind
	who := actions.Actor{Kind: cause.ActorKind}
	if cause.Trust == "agent" {
		who.Kind = "agent"
	}
	repo, err := s.actionsRepoURL(ctx, ev.RepoID)
	if err != nil {
		return err
	}
	str := func(k string) string { v, _ := p.Run[k].(string); return v }
	num := func(k string) int64 { v, _ := p.Run[k].(float64); return int64(v) }
	name, file := str("name"), str("path")
	if name == "" {
		name = path.Base(file)
	}
	run := p.Run
	run["id"], run["run_number"], run["run_attempt"] = int64(id), num("run_number"), num("run_attempt")
	run["name"], run["display_title"] = name, name
	run["html_url"] = fmt.Sprintf("%s/actions/runs/%d", repo, num("run_number"))
	run["actor"] = map[string]any{"login": str("actor")}
	run["triggering_actor"] = run["actor"]
	run["pull_requests"] = []any{}
	if n, ok := strings.CutPrefix(str("ref"), "refs/pull/"); ok {
		number, _, _ := strings.Cut(n, "/")
		if v, err := strconv.ParseInt(number, 10, 64); err == nil {
			run["pull_requests"] = []any{map[string]any{"number": v}}
		}
		run["head_branch"] = cause.HeadRef
	}
	branch, _ := run["head_branch"].(string)
	return s.triggerDefault(ctx, svc, ev, trigger{event: "workflow_run", action: p.Action, names: []string{name, file},
		filterRef: "refs/heads/" + branch, chain: int(cause.Chain) + 1,
		nonce: fmt.Sprintf("%d.%d", int64(id), num("run_attempt")),
		payload: map[string]any{"action": p.Action, "workflow_run": run,
			"workflow": map[string]any{"name": name, "path": file}}}, who)
}

// triggerDispatch runs on: repository_dispatch.
func (s *Server) triggerDispatch(ctx context.Context, svc *actions.Service, ev db.ActionsEventsRow) error {
	var p struct {
		EventType     string         `json:"event_type"`
		ClientPayload map[string]any `json:"client_payload"`
	}
	if err := json.Unmarshal(ev.Payload, &p); err != nil || p.EventType == "" {
		return nil
	}
	return s.triggerDefault(ctx, svc, ev, trigger{event: "repository_dispatch", action: p.EventType,
		nonce: strconv.FormatInt(ev.Seq, 10), payload: map[string]any{"action": p.EventType, "branch": ev.DefaultBranch,
			"client_payload": p.ClientPayload}}, actions.Actor{Kind: ev.ActorKind})
}

// actionsRepoURL is repo's page.
func (s *Server) actionsRepoURL(ctx context.Context, repo uuid.UUID) (string, error) {
	n, err := s.store.Queries().ActionsRepoPath(ctx, repo)
	return strings.TrimSuffix(s.baseURL, "/") + "/" + n, err
}

// maxEventJSON is the most a run's github.event takes as JSON: Postgres
// spaces it out, and keeps at most 64 KiB (00064).
const maxEventJSON = 40 << 10

// fitPayload shortens an issue's, a comment's and a pull request's texts, and drops what an
// edit changed, until the event fits a run.
func fitPayload(p map[string]any) {
	size := func() int { b, _ := json.Marshal(p); return len(b) }
	if size() <= maxEventJSON {
		return
	}
	delete(p, "changes")
	for lim := maxEventJSON / 2; lim > 0 && size() > maxEventJSON; lim /= 2 {
		for _, k := range []string{"issue", "comment", "pull_request"} {
			if o, ok := p[k].(map[string]any); ok {
				if b, ok := o["body"].(string); ok && len(b) > lim {
					for b = b[:lim]; !utf8.ValidString(b); b = b[:len(b)-1] {
					}
					o["body"] = b
				}
			}
		}
	}
}

// maxClientPayload is the most a repository_dispatch's client_payload
// takes as JSON.
const maxClientPayload = 32 << 10

// DispatchRepository emits the event on: repository_dispatch runs for.
func (s *Server) DispatchRepository(ctx context.Context, req api.DispatchRepositoryRequestObject) (api.DispatchRepositoryResponseObject, error) {
	r := s.repoFrom(ctx)
	if r.Archived {
		return nil, problem(http.StatusConflict, "archived", "The repository is archived.")
	}
	b, err := json.Marshal(req.Body.ClientPayload)
	if err != nil {
		return nil, invalid("client_payload", err.Error())
	}
	if len(b) > maxClientPayload {
		return nil, invalid("client_payload", "it's more than 32 KiB of JSON")
	}
	if strings.Contains(string(b), `\u0000`) || strings.Contains(req.Body.EventType, "\x00") {
		return nil, invalid("client_payload", "it has a NUL character")
	}
	payload := req.Body.ClientPayload
	if payload == nil {
		payload = map[string]any{}
	}
	emit(ctx, "repository.dispatched", "repo.actions.read", map[string]any{"event_type": req.Body.EventType, "client_payload": payload})
	st := stateFrom(ctx)
	st.resource = "repo:" + r.ID
	st.detail = map[string]any{"event_type": req.Body.EventType} // the payload may hold anything
	return api.DispatchRepository204Response{}, nil
}
