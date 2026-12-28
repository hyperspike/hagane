package server

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/store/db"
)

// More triggers (00288, s4-actions.md §3): create, delete, label, fork,
// check_run and check_suite, with GitHub's payloads as far as they go.
// create runs the created ref's workflows, as its push does; the others
// run the default branch's, at its tip. What a job does with its own token
// runs none of them, as on GitHub, so a workflow can't start itself: a tag
// it pushes, a label it makes, a check run it posts.

// byJob says ev is what a job did with its own token (the enterprise's
// Actions bot). As GitHub's "Triggering a workflow from a workflow" has
// it, that runs no workflows: not push, create, delete, release, issues,
// issue_comment, label, fork, check_run or check_suite. Its exceptions
// are workflow_dispatch and repository_dispatch, which run, and a pull
// request's opened, synchronize and reopened, whose pull_request runs wait
// for approval (and pull_request_target's don't run). Other bots, agents
// and people's tokens are unchanged.
func (s *Server) byJob(ctx context.Context, ev db.ActionsEventsRow) (bool, error) {
	return s.store.Queries().ActionsByJob(ctx, db.ActionsByJobParams{Enterprise: ev.EnterpriseID, Actor: ev.ActorID})
}

// jobPushed is what's left of a push a job made with its own token (or of
// byJob's err): no runs, but a push to the default branch still moves its
// schedules, which are always the default branch's.
func (s *Server) jobPushed(ctx context.Context, ev db.ActionsEventsRow, err error, ref, sha string) error {
	if err != nil || ref != "refs/heads/"+ev.DefaultBranch {
		return err
	}
	return s.rebuildSchedules(AsService(ctx), RepoKey{ID: ev.RepoID.String(), GitdbID: ev.GitdbID}, ev, sha)
}

// refNameKind is a full branch or tag ref's name and GitHub's ref_type.
func refNameKind(ref string) (name, kind string, ok bool) {
	if n, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
		return n, "branch", true
	}
	if n, ok := strings.CutPrefix(ref, "refs/tags/"); ok {
		return n, "tag", true
	}
	return "", "", false
}

// createTrigger is on: create for a new branch or tag, at it, as the push
// that made it runs; ok false when it runs nothing. A job's push runs
// neither, so triggerEvent asks for none.
func (s *Server) createTrigger(ctx context.Context, ev db.ActionsEventsRow, ref, sha string) (trigger, bool, error) {
	name, kind, ok := refNameKind(ref)
	if !ok {
		return trigger{}, false, nil
	}
	var repo struct{ Description string }
	raw, err := s.store.Queries().ActionsRepoJSON(ctx, ev.RepoID)
	if err != nil {
		return trigger{}, false, err
	}
	_ = json.Unmarshal(raw, &repo)
	var desc any
	if repo.Description != "" {
		desc = repo.Description
	}
	return trigger{event: "create", ref: ref, sha: sha, nonce: strconv.FormatInt(ev.Seq, 10),
		payload: map[string]any{"ref": name, "ref_type": kind, "master_branch": ev.DefaultBranch, "description": desc,
			"pusher_type": "user"}}, true, nil
}

// triggerDelete runs on: delete for a branch or tag deleted.
func (s *Server) triggerDelete(ctx context.Context, svc *actions.Service, ev db.ActionsEventsRow) error {
	var p struct{ Ref string }
	if err := json.Unmarshal(ev.Payload, &p); err != nil {
		return nil
	}
	name, kind, ok := refNameKind(p.Ref)
	if !ok {
		return nil
	}
	if job, err := s.byJob(ctx, ev); err != nil || job {
		return err
	}
	return s.triggerDefault(ctx, svc, ev, trigger{event: "delete", nonce: strconv.FormatInt(ev.Seq, 10),
		payload: map[string]any{"ref": name, "ref_type": kind, "pusher_type": "user"}}, actions.Actor{Kind: ev.ActorKind})
}

// ghLabel is a label as GitHub's events have it.
func ghLabel(l map[string]any) map[string]any {
	if l == nil {
		return nil
	}
	color, _ := l["color"].(string)
	desc := l["description"]
	if desc == "" {
		desc = nil
	}
	return map[string]any{"id": l["id"], "name": l["name"], "color": strings.TrimPrefix(color, "#"), "description": desc,
		"default": false}
}

// triggerLabel runs on: label for a repo's label made, changed or deleted.
func (s *Server) triggerLabel(ctx context.Context, svc *actions.Service, ev db.ActionsEventsRow) error {
	_, action, _ := strings.Cut(ev.Type, ".")
	if action != "created" && action != "edited" && action != "deleted" {
		return nil
	}
	var p struct {
		Label   map[string]any
		Changes struct{ From map[string]any }
	}
	if err := json.Unmarshal(ev.Payload, &p); err != nil || p.Label == nil {
		return nil
	}
	if job, err := s.byJob(ctx, ev); err != nil || job {
		return err
	}
	label := ghLabel(p.Label)
	payload := map[string]any{"action": action, "label": label}
	if action == "edited" {
		// GitHub's changes: each of name, color and description that
		// changed, with what it was.
		changes := map[string]any{}
		if was := ghLabel(p.Changes.From); was != nil {
			for _, k := range []string{"name", "color", "description"} {
				if was[k] != label[k] {
					changes[k] = map[string]any{"from": was[k]}
				}
			}
		}
		payload["changes"] = changes
	}
	return s.triggerDefault(ctx, svc, ev, trigger{event: "label", action: action, nonce: strconv.FormatInt(ev.Seq, 10),
		payload: payload}, actions.Actor{Kind: ev.ActorKind})
}

// triggerFork runs on: fork in the repo a fork was made from. The event
// is the fork's; the run is the source's, for whoever forked it.
func (s *Server) triggerFork(ctx context.Context, svc *actions.Service, ev db.ActionsEventsRow) error {
	if job, err := s.byJob(ctx, ev); err != nil || job {
		return err
	}
	src, err := s.store.Queries().ActionsForkSource(ctx, db.ActionsForkSourceParams{Enterprise: ev.EnterpriseID, Fork: ev.RepoID})
	if err != nil || len(src) == 0 {
		return err // gone, archived, or another enterprise's
	}
	raw, err := s.store.Queries().ActionsRepoJSON(ctx, ev.RepoID)
	if err != nil {
		return err
	}
	var forkee map[string]any
	if err := json.Unmarshal(raw, &forkee); err != nil || forkee == nil {
		return err // the fork is gone already
	}
	if n, _ := forkee["full_name"].(string); n != "" {
		forkee["html_url"] = strings.TrimSuffix(s.baseURL, "/") + "/" + n
	}
	ev.RepoID, ev.GitdbID, ev.DefaultBranch = src[0].RepoID, src[0].GitdbID, src[0].DefaultBranch
	return s.triggerDefault(ctx, svc, ev, trigger{event: "fork", nonce: strconv.FormatInt(ev.Seq, 10),
		payload: map[string]any{"forkee": forkee}}, actions.Actor{Kind: ev.ActorKind})
}

// checkActions are the check_run and check_suite types Hagane has.
var checkActions = map[string]bool{"check_run.created": true, "check_run.completed": true, "check_run.rerequested": true,
	"check_suite.completed": true}

// triggerCheck runs on: check_run and on: check_suite. Actions' own jobs'
// check runs make no events, and what a job posts with its own token runs
// nothing: either would let a workflow start itself.
func (s *Server) triggerCheck(ctx context.Context, svc *actions.Service, ev db.ActionsEventsRow) error {
	if !checkActions[ev.Type] {
		return nil
	}
	family, action, _ := strings.Cut(ev.Type, ".")
	var p struct {
		Run   *checkRunEvent   `json:"check_run"`
		Suite *checkSuiteEvent `json:"check_suite"`
	}
	if err := json.Unmarshal(ev.Payload, &p); err != nil || p.Suite == nil || (family == "check_run" && p.Run == nil) {
		return nil
	}
	if job, err := s.byJob(ctx, ev); err != nil || job {
		return err
	}
	repo, err := s.actionsRepoURL(ctx, ev.RepoID)
	if err != nil {
		return err
	}
	sha := p.Suite.HeadSha
	rows, err := s.store.Queries().ActionsShaPulls(ctx, db.ActionsShaPullsParams{Repo: ev.RepoID, Sha: sha})
	if err != nil {
		return err
	}
	pulls := []any{}
	var branch any
	for _, r := range rows {
		pulls = append(pulls, map[string]any{"number": r.Number, "head": map[string]any{"ref": r.HeadRef, "sha": sha},
			"base": map[string]any{"ref": r.BaseRef, "sha": r.BaseSha}})
		if branch == nil {
			branch = r.HeadRef
		}
	}
	app := map[string]any{"slug": p.Suite.Creator.Login, "name": p.Suite.Creator.Login}
	var payload map[string]any
	if family == "check_suite" {
		payload = map[string]any{"action": action, "check_suite": map[string]any{"id": p.Suite.ID, "head_sha": sha,
			"head_branch": branch, "before": nil, "after": sha, "status": p.Suite.Status, "conclusion": orNull(p.Suite.Conclusion),
			"app": app, "pull_requests": pulls, "latest_check_runs_count": p.Suite.CheckRuns,
			"created_at": orNull(p.Suite.CreatedAt), "updated_at": orNull(p.Suite.UpdatedAt)}}
	} else {
		r := p.Run
		payload = map[string]any{"action": action, "check_run": map[string]any{"id": r.ID, "name": r.Name, "head_sha": r.HeadSha,
			"status": r.Status, "conclusion": orNull(r.Conclusion), "started_at": orNull(r.StartedAt),
			"completed_at": orNull(r.CompletedAt), "external_id": r.ExternalID, "details_url": r.DetailsURL,
			"html_url": repo + "/checks/" + r.ID,
			"output": map[string]any{"title": orNull(r.Title), "summary": orNull(r.Summary), "text": orNull(r.Text),
				"annotations_count": r.Annotations.Notice + r.Annotations.Warning + r.Annotations.Failure},
			"check_suite": map[string]any{"id": p.Suite.ID, "head_sha": sha, "head_branch": branch},
			"app":         app, "pull_requests": pulls}}
	}
	return s.triggerDefault(ctx, svc, ev, trigger{event: family, action: action, nonce: strconv.FormatInt(ev.Seq, 10),
		payload: payload}, actions.Actor{Kind: ev.ActorKind})
}

// orNull is s, or null when it's empty, as GitHub's payloads have them.
func orNull(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// checkRunEvent is a check run as its check_run.* event carries it: the
// API's, with the summary and text cut to maxCheckEventText.
type checkRunEvent struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	HeadSha     string `json:"head_sha"`
	Status      string `json:"status"`
	Conclusion  string `json:"conclusion"`
	Title       string `json:"title"`
	Summary     string `json:"summary"`
	Text        string `json:"text"`
	DetailsURL  string `json:"details_url"`
	ExternalID  string `json:"external_id"`
	StartedAt   string `json:"started_at"`
	CompletedAt string `json:"completed_at"`
	Annotations struct {
		Notice  int `json:"notice"`
		Warning int `json:"warning"`
		Failure int `json:"failure"`
	} `json:"annotations"`
}

// checkSuiteEvent is a check suite: a creator's check runs on a commit,
// which plays the part of GitHub's app (check-runs.md, decision 1).
type checkSuiteEvent struct {
	ID         string `json:"id"`
	HeadSha    string `json:"head_sha"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Creator    struct {
		Login string `json:"login"`
	} `json:"creator"`
	CheckRuns int    `json:"check_runs,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// checkSuiteID names creator's suite on sha in repo: there's no row, so
// it's derived, and the same for each of its runs.
func checkSuiteID(repo uuid.UUID, sha string, creator *uuid.UUID) uuid.UUID {
	c := uuid.Nil
	if creator != nil {
		c = *creator
	}
	return uuid.NewSHA1(repo, []byte(sha+"/"+c.String()))
}

// suiteConclusion is a suite's conclusion from its runs': the first of
// action_required, cancelled, timed_out and failure any has; else
// skipped or neutral when all are; else success.
func suiteConclusion(cs []string) string {
	has := map[string]bool{}
	for _, c := range cs {
		has[c] = true
	}
	for _, c := range []string{"action_required", "cancelled", "timed_out", "failure"} {
		if has[c] {
			return c
		}
	}
	switch {
	case len(has) == 1 && has["skipped"]:
		return "skipped"
	case !has["success"] && has["neutral"]:
		return "neutral"
	}
	return "success"
}
