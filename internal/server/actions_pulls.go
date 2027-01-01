package server

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/store/db"
)

// pull_request runs beyond opened, synchronize and reopened (#23,
// docs/dogfood.md): labeled, unlabeled, edited, ready_for_review and
// converted_to_draft, each only for a workflow whose types: names it; and
// the github.event of every pull_request run in GitHub's shape, read from
// the database (hagane_actions_pull, 00005) rather than from the event.

// actionsPull is what hagane_actions_pull returns.
type actionsPull struct {
	Author      uuid.UUID      `json:"author"`
	Sender      map[string]any `json:"sender"`
	PullRequest map[string]any `json:"pull_request"`
	refs        struct{ Head, Base struct{ Ref, Sha string } }
}

// readPull reads pull request number as the worker sees it: nil when
// there's no such pull request (or it's gone).
func (s *Server) readPull(ctx context.Context, ev db.ActionsEventsRow, number int64) (*actionsPull, error) {
	raw, err := s.store.Queries().ActionsPull(ctx, db.ActionsPullParams{Repo: ev.RepoID, Number: number, Actor: ev.ActorID})
	if err != nil {
		return nil, err
	}
	var p *actionsPull
	if err := json.Unmarshal(raw, &p); err != nil || p == nil || p.PullRequest == nil {
		return nil, err
	}
	var refs struct {
		PullRequest struct{ Head, Base struct{ Ref, Sha string } } `json:"pull_request"`
	}
	if err := json.Unmarshal(raw, &refs); err != nil {
		return nil, err
	}
	p.refs.Head, p.refs.Base = refs.PullRequest.Head, refs.PullRequest.Base
	return p, nil
}

// pullChanged is the pull_request trigger for a pull request's label, edit
// or change of draft. isPull is false for an issue's label, which is the
// issues event's; t is nil when nothing runs: what a job did with its own
// token, as a label it makes runs nothing (byJob), or a pull request whose
// head branch is gone.
func (s *Server) pullChanged(ctx context.Context, ev db.ActionsEventsRow) (t *trigger, isPull bool, err error) {
	family, action, _ := strings.Cut(ev.Type, ".")
	var p struct {
		Pull  *struct{ Number int64 } `json:"pull"`
		Issue *struct {
			Number      int64
			PullRequest bool `json:"pull_request"`
		} `json:"issue"`
		Changes map[string]any `json:"changes"`
	}
	if err := json.Unmarshal(ev.Payload, &p); err != nil {
		return nil, family == "pull", nil
	}
	extra := map[string]any{}
	var number int64
	switch {
	case family == "pull" && p.Pull != nil:
		number = p.Pull.Number
		if action == "edited" && p.Changes != nil {
			extra["changes"] = p.Changes
		}
	case family == "issue" && p.Issue != nil && p.Issue.PullRequest:
		number = p.Issue.Number
		l, _ := p.Changes["label"].(map[string]any)
		extra["label"] = ghLabel(l)
	default:
		return nil, family == "pull", nil
	}
	if job, err := s.byJob(ctx, ev); err != nil || job {
		return nil, true, err
	}
	pr, err := s.readPull(ctx, ev, number)
	if err != nil || pr == nil || pr.refs.Head.Sha == "" {
		return nil, true, err
	}
	return &trigger{event: "pull_request", action: action, ref: "refs/heads/" + pr.refs.Head.Ref, sha: pr.refs.Head.Sha,
		before: pr.refs.Base.Sha, number: number, headRef: pr.refs.Head.Ref, baseRef: pr.refs.Base.Ref,
		// Each label or edit is its own, even at the same head.
		nonce: strconv.FormatInt(ev.Seq, 10), payload: extra, pull: pr, author: pr.Author}, true, nil
}

// pullPayload is a pull_request run's github.event, as GitHub's: the pull
// request (number, title, state, draft, user, labels, and head and base
// with their repos), the repository, the sender, and a label's or an
// edit's own fields from t.payload. The head and base shas are t's, the
// event's own, where the database may have moved on.
func (s *Server) pullPayload(ctx context.Context, ev db.ActionsEventsRow, t trigger) (map[string]any, error) {
	payload := map[string]any{}
	for k, v := range t.payload {
		payload[k] = v
	}
	payload["action"], payload["number"] = t.action, t.number
	pr := t.pull
	if pr == nil {
		var err error
		if pr, err = s.readPull(ctx, ev, t.number); err != nil {
			return nil, err
		}
	}
	if pr == nil {
		// Gone meanwhile: what the event itself says.
		payload["pull_request"] = map[string]any{"number": t.number, "head": map[string]any{"ref": t.headRef, "sha": t.sha},
			"base": map[string]any{"ref": t.baseRef, "sha": t.before}}
		return payload, nil
	}
	repo, err := s.actionsRepoURL(ctx, ev.RepoID)
	if err != nil {
		return nil, err
	}
	p := pr.PullRequest
	p["html_url"] = repo + "/pulls/" + strconv.FormatInt(t.number, 10)
	for k, sha := range map[string]string{"head": t.sha, "base": t.before} {
		if b, ok := p[k].(map[string]any); ok && sha != "" {
			b["sha"] = sha
		}
	}
	payload["pull_request"] = p
	payload["sender"] = pr.Sender
	raw, err := s.store.Queries().ActionsRepoJSON(ctx, ev.RepoID)
	if err != nil {
		return nil, err
	}
	var r map[string]any
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	if r != nil {
		r["html_url"] = repo
		payload["repository"] = r
	}
	fitPayload(payload)
	return payload, nil
}
