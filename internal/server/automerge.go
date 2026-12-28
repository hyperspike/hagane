package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/wake"
)

// Auto-merge (00046). Enabling records who asked, with which credential,
// and how to merge; a worker then tries the merge as them, through the
// middleware a mergePull request has, whenever it's due: at once, after a
// write that may unblock it (a status, a review, a push), and otherwise
// backing off. A try that's blocked, a draft, or conflicted waits; one
// refused for want of permission, or for a pull request that's closed,
// ends auto-merge.

func autoMergeAPI(a db.PullAutoMerge, by map[uuid.UUID]api.PrincipalRef) api.AutoMerge {
	id := a.EnabledBy
	return api.AutoMerge{EnabledBy: refOf(by, &id), Method: api.MergeMethod(a.Method), CommitTitle: a.CommitTitle,
		CommitMessage: a.CommitMessage, EnabledAt: a.EnabledAt, LastError: a.LastError}
}

func (s *Server) EnablePullAutoMerge(ctx context.Context, req api.EnablePullAutoMergeRequestObject) (api.EnablePullAutoMergeResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	i, p, err := s.getPull(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	if err := pullOpen(i, p); err != nil {
		return nil, err
	}
	b := req.Body
	method := api.MergeMethodMerge
	if b.Method != nil {
		method = *b.Method
	}
	cred := credentialFrom(ctx)
	if cred == nil {
		return nil, problem(http.StatusUnauthorized, "unauthenticated", "Sign in.")
	}
	// A merge commit the base refuses would only fail later: refuse it now.
	if method == api.MergeMethodMerge {
		if err := s.linearCheck(ctx, sc.repo, fullRef(p.BaseRef), string(method), "", "", "enablePullAutoMerge"); err != nil {
			return nil, err
		}
	}
	// What an agent couldn't merge now, it can't have merged later.
	head, base, err := s.tips(ctx, sc, i, p)
	if err != nil {
		return nil, err
	}
	if err := s.hiddenRange(ctx, sc.repo, base, head); err != nil {
		return nil, err
	}
	credID := uuid.MustParse(cred.ID)
	if _, err := q(ctx).EnableAutoMerge(ctx, db.EnableAutoMergeParams{IssueID: i.ID, RepoID: sc.rid, EnabledBy: uuid.MustParse(sc.p.ID),
		CredentialID: &credID, CredentialKind: cred.Kind, Method: string(method), CommitTitle: b.CommitTitle,
		CommitMessage: b.CommitMessage, At: s.now()}); err != nil {
		return nil, internalError(err)
	}
	if err := s.timeline(ctx, sc, i.ID, "auto_merge_enabled", map[string]any{"method": method}); err != nil {
		return nil, internalError(err)
	}
	out, err := s.reread(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	pullAudited(ctx, i, map[string]any{"method": method})
	pullEvent(ctx, "pull.automerge.enabled", out, nil)
	return api.EnablePullAutoMerge200JSONResponse(out), nil
}

func (s *Server) DisablePullAutoMerge(ctx context.Context, req api.DisablePullAutoMergeRequestObject) (api.DisablePullAutoMergeResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	i, _, err := s.getPull(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	n, err := q(ctx).DisableAutoMerge(ctx, i.ID)
	if err != nil {
		return nil, internalError(err)
	}
	if n > 0 {
		if err := s.timeline(ctx, sc, i.ID, "auto_merge_disabled", map[string]any{"reason": "disabled"}); err != nil {
			return nil, internalError(err)
		}
	}
	out, err := s.reread(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	pullAudited(ctx, i, map[string]any{"was_enabled": n > 0})
	if n > 0 {
		pullEvent(ctx, "pull.automerge.disabled", out, map[string]any{"reason": "disabled"})
	}
	return api.DisablePullAutoMerge200JSONResponse(out), nil
}

// nudgeAutoMerge makes the repo's auto-merges (those with head sha, or
// all) due now: a write may have unblocked them.
func (s *Server) nudgeAutoMerge(ctx context.Context, rid uuid.UUID, sha string) error {
	var shaP *string
	if sha != "" {
		shaP = &sha
	}
	return q(ctx).AutoMergeNudge(ctx, db.AutoMergeNudgeParams{RepoID: rid, Sha: shaP, At: s.now()})
}

type autoMergeKey struct{}

// autoMerging says the request is auto-merge's merge.
func autoMerging(ctx context.Context) bool { return ctx.Value(autoMergeKey{}) != nil }

// RunAutoMerge tries due auto-merges until ctx ends: when one is enabled
// or nudged (wake.AutoMerge), and every interval, or wake.Idle while the
// notices arrive, for the retries.
func (s *Server) RunAutoMerge(ctx context.Context, interval time.Duration) {
	p := s.wake.Subscribe(wake.AutoMerge)
	for {
		if err := metrics.Run(ctx, "auto_merge", func(ctx context.Context) error { _, err := s.AutoMerges(ctx); return err }); err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("auto-merge", "err", err)
		}
		if !p.Wait(ctx, interval) {
			return
		}
	}
}

// AutoMerges tries the auto-merges due now, and says how many merged.
func (s *Server) AutoMerges(ctx context.Context) (int, error) {
	qs := s.store.Queries()
	due, err := qs.AutoMergeDue(ctx, db.AutoMergeDueParams{At: s.now(), Lim: 50})
	if err != nil {
		return 0, err
	}
	merged := 0
	for _, d := range due {
		r := autoMergeTry{AutoMergeDueRow: d}
		cancel := func(reason string) error {
			return qs.AutoMergeCancel(ctx, db.AutoMergeCancelParams{IssueID: r.IssueID, Reason: reason, At: s.now()})
		}
		switch {
		case !r.Open:
			if err := cancel("closed"); err != nil {
				return merged, err
			}
			continue
		case !r.CredentialLive:
			if err := cancel("credential_ended"); err != nil {
				return merged, err
			}
			continue
		}
		_, err := s.mergeAs(ctx, r)
		var prob *Problem
		if errors.As(err, &prob) && prob.Code == "merge_queue" {
			// The base merges through its queue: queue it instead, as them.
			r.QueueInstead = true
			if _, err = s.mergeAs(ctx, r); err == nil || (errors.As(err, &prob) && prob.Code == "queued") {
				if err := cancel("queued"); err != nil {
					return merged, err
				}
				continue
			}
		}
		switch {
		case err == nil:
			merged++
		case errors.As(err, &prob) && prob.Code == "hidden_from_agents":
			err = cancel("hidden_from_agents")
		case errors.As(err, &prob) && (prob.Status == http.StatusUnauthorized || prob.Status == http.StatusForbidden ||
			prob.Status == http.StatusNotFound):
			err = cancel("no_permission")
		case errors.As(err, &prob) && (prob.Code == "merged" || prob.Code == "not_open"):
			err = cancel("closed")
		case errors.As(err, &prob) && prob.Status < 500:
			// Blocked, a draft, conflicted, a branch gone: wait for a nudge,
			// or try again later.
			err = qs.AutoMergeRetry(ctx, db.AutoMergeRetryParams{IssueID: r.IssueID, Err: prob.Detail, NextAt: s.now().Add(backoff(r.Attempts))})
		default:
			slog.Warn("auto-merge: a try failed", "pull", r.Owner+"/"+r.Repo+"#"+strconv.FormatInt(r.Number, 10), "err", err)
			err = qs.AutoMergeRetry(ctx, db.AutoMergeRetryParams{IssueID: r.IssueID, Err: "internal error",
				NextAt: s.now().Add(backoff(r.Attempts))})
		}
		if err != nil {
			return merged, err
		}
	}
	return merged, nil
}

// backoff: 30s doubling to 15 minutes.
func backoff(attempts int32) time.Duration {
	d := 30 * time.Second
	for n := int32(0); n < attempts && d < 15*time.Minute; n++ {
		d *= 2
	}
	return min(d, 15*time.Minute)
}

// mergeAs runs mergePull for an auto-merge as its enabler, with the
// middleware a request has: the enabler's permissions (narrowed by the
// token they enabled it with), the rules, audit and the outbox.
// autoMergeTry is a due auto-merge, and whether to queue it instead.
type autoMergeTry struct {
	db.AutoMergeDueRow
	QueueInstead bool
}

func (s *Server) mergeAs(ctx context.Context, r autoMergeTry) (any, error) {
	p := &Principal{ID: r.EnabledBy.String(), Login: r.Login, Kind: r.Kind, Enterprise: r.EnterpriseID.String(), GitdbUser: r.GitdbUser}
	if r.Kind == "agent" {
		p.OnBehalfOf, p.OnBehalfLogin = r.OnBehalfOf.String(), r.OnBehalfLogin
	}
	method := api.MergeMethod(r.Method)
	body := api.MergePullJSONRequestBody{Method: &method, CommitTitle: r.CommitTitle, CommitMessage: r.CommitMessage}
	call := pullCall{owner: r.Owner, repo: r.Repo, number: r.Number, cred: r.CredentialID}
	if r.QueueInstead {
		return s.runAs(ctx, p, call, "EnqueuePull", func(ctx context.Context) (any, error) {
			return s.EnqueuePull(ctx, api.EnqueuePullRequestObject{Owner: r.Owner, Repo: r.Repo, Number: r.Number})
		})
	}
	return s.runAs(ctx, p, call, "MergePull", func(ctx context.Context) (any, error) {
		return s.MergePull(ctx, api.MergePullRequestObject{Owner: r.Owner, Repo: r.Repo, Number: r.Number, Body: &body})
	})
}

// pullCall is the pull request a call made for someone is about, and the
// token (if any) that narrows it.
type pullCall struct {
	owner, repo string
	number      int64
	cred        uuid.UUID
}

// runAs runs operation (a PUT on a pull request) as p, through the
// middleware a request has: authorize, agent policy, audit and the
// outbox, in one transaction.
func (s *Server) runAs(ctx context.Context, p *Principal, c pullCall, operation string, call func(context.Context) (any, error)) (any, error) {
	ctx = context.WithValue(ctx, principalKey, p)
	if c.cred != uuid.Nil {
		ctx = context.WithValue(ctx, credentialKey, &Credential{ID: c.cred.String(), Kind: "token", Principal: p.ID})
	}
	ctx = context.WithValue(ctx, autoMergeKey{}, true)
	num := strconv.FormatInt(c.number, 10)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, "/api/v1/repos/"+c.owner+"/"+c.repo+"/pulls/"+num, http.NoBody)
	if err != nil {
		return nil, err
	}
	req.SetPathValue("owner", c.owner)
	req.SetPathValue("repo", c.repo)
	req.SetPathValue("number", num)
	req.Header.Set("User-Agent", "hagane-auto-merge")
	h := StrictHandlerFunc(func(ctx context.Context, _ http.ResponseWriter, _ *http.Request, _ any) (any, error) {
		return call(ctx)
	})
	for _, m := range []StrictMiddlewareFunc{s.audit, s.agentPolicy, s.authorize, s.txMiddleware, surface("public")} {
		h = m(h, operation)
	}
	return h(ctx, httptest.NewRecorder(), req, nil)
}
