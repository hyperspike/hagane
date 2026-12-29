package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Push events (00044). Hagane consumes gitdb's ref stream, every committed
// ref change by git or API, and for each branch or tag change:
//
//   - writes push.created, push.updated or push.deleted to the outbox
//     (readable with repo.contents.read);
//   - moves open pull requests whose head it is: head_sha, a head_updated
//     entry, pull.synchronize, and a fork's head mirrored into the base.
//     Hagane's own writes (updating a branch, applying suggestions) record
//     this in their request; the stream then finds nothing to do;
//   - records who pushed: each branch's last pusher, and each pull request
//     head's (00471), and asks for the reviews of the approval rules a new
//     head brings in (approval_rule_requests.go);
//   - for a pull request whose base it is, records the new base, and if the
//     head is now in the base (pushed there outside Hagane), notes the pull
//     request merged, by the pusher. Hagane's own merges are skipped.
//
// It runs as no one, through the worker functions of 00044, resuming from
// a stored cursor; delivery is at least once, and each (repo, generation)
// is handled once.

const pushStream = "refs"

// RunPushes consumes the ref stream until ctx ends, starting again after
// a failure, and prunes what it has handled after 30 days.
func (s *Server) RunPushes(ctx context.Context) {
	pruned := time.Time{}
	for ctx.Err() == nil {
		if err := s.Pushes(ctx); err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("pushes: the ref stream stopped", "err", err)
		}
		if time.Since(pruned) > time.Hour {
			if n, err := s.store.Queries().PushPrune(ctx, s.now().Add(-30*24*time.Hour)); err != nil {
				slog.Warn("pushes: prune", "err", err)
			} else if n > 0 {
				slog.Info("pushes: pruned", "seen", n)
			}
			pruned = time.Now()
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

// Pushes handles the ref stream from the stored cursor until it ends (the
// fake's once it has caught up). The first run starts from now.
func (s *Server) Pushes(ctx context.Context) error {
	qs := s.store.Queries()
	cur, err := qs.PushCursor(ctx, pushStream)
	if err != nil {
		return err
	}
	err = s.git.StreamRefUpdates(AsService(ctx), cur, func(evs []RefEvent, next string) error {
		for _, ev := range evs {
			if err := s.handlePush(ctx, ev); err != nil {
				return err
			}
		}
		return qs.PushSetCursor(ctx, db.PushSetCursorParams{Name: pushStream, Cursor: next, At: s.now()})
	})
	if errors.Is(err, ErrCursorLost) {
		slog.Warn("pushes: the cursor is lost; starting again from now")
		return qs.PushSetCursor(ctx, db.PushSetCursorParams{Name: pushStream, Cursor: "", At: s.now()})
	}
	return err
}

func (s *Server) handlePush(ctx context.Context, ev RefEvent) error {
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	qs := db.New(tx)
	var rid *uuid.UUID
	if ev.Repo.ID != "" {
		rid = ptrUUID(ev.Repo.ID)
	}
	repos, err := qs.PushBegin(ctx, db.PushBeginParams{RepoID: rid, GitdbID: ev.Repo.GitdbID, Generation: ev.Generation, At: s.now()})
	if err != nil || len(repos) == 0 {
		return err // handled already, or not a Hagane repo
	}
	repo := repos[0]
	key := RepoKey{ID: repo.ID.String(), GitdbID: repo.GitdbID}
	// Its push mirrors are due now (00271).
	if err := qs.MirrorPushed(ctx, db.MirrorPushedParams{RepoID: repo.ID, Now: s.now()}); err != nil {
		return err
	}
	// Its secret alerts may have changed: the overview reads it again (00356).
	if err := qs.VulnerabilityDirty(ctx, repo.ID); err != nil {
		return err
	}
	var actor *uuid.UUID
	pusher := map[string]any{"login": "", "kind": ""}
	acts, err := qs.PushActor(ctx, db.PushActorParams{Principal: ev.Principal, ActingFor: ev.ActingFor})
	if err != nil {
		return err
	}
	var act db.PushActorRow
	if len(acts) > 0 {
		a := acts[0]
		act = a
		actor = &a.ID
		pusher = map[string]any{"login": a.Login, "kind": a.Kind}
		if a.OnBehalfLogin != "" {
			pusher["on_behalf_of"] = a.OnBehalfLogin
		}
	}
	// Hagane's own write (as its service account, for no one): its
	// request has recorded what it did.
	byHagane := actor == nil && ev.ActingFor == 0 && ev.Via == "api"
	at := ev.At
	if at.IsZero() {
		at = s.now()
	}
	// What the push closes, once what it did is recorded; and its signals
	// (push_signals.go).
	var closing []func()
	if actor != nil && !byHagane {
		closing = append(closing, func() { s.pushSignals(ctx, repo, key, ev, act) })
	}
	owner, name, _ := strings.Cut(repo.FullName, "/")
	row := workerRepo(repo.ID, repo.GitdbID, owner, name)
	for _, u := range ev.Updates {
		branch, isBranch := strings.CutPrefix(u.Name, "refs/heads/")
		if !isBranch && !strings.HasPrefix(u.Name, "refs/tags/") {
			continue
		}
		typ := "push.updated"
		switch {
		case u.Old == "":
			typ = "push.created"
		case u.New == "":
			typ = "push.deleted"
		}
		body := map[string]any{"ref": u.Name, "before": u.Old, "after": u.New, "via": ev.Via,
			"repository": map[string]any{"id": repo.ID, "full_name": repo.FullName}, "pusher": pusher,
			"created": u.Old == "", "deleted": u.New == "", "forced": false}
		if isBranch && u.New != "" {
			s.pushCommits(ctx, key, u, ev.Updates, body)
		}
		payload, _ := json.Marshal(body)
		if err := qs.PushEvent(ctx, db.PushEventParams{RepoID: repo.ID, Type: typ, Perm: "repo.contents.read", Actor: actor,
			Payload: payload, At: at}); err != nil {
			return err
		}
		// A push over git under its pusher's emergency override is audited
		// here: it has no request of its own (an API write's records it).
		if actor != nil && !byHagane && ev.Via != "api" {
			var when *time.Time
			if !ev.At.IsZero() {
				when = &ev.At
			}
			d, _ := json.Marshal(map[string]any{"ref": u.Name, "before": u.Old, "after": u.New, "via": ev.Via})
			if _, err := qs.OverrideUsed(ctx, db.OverrideUsedParams{Principal: *actor, RepoID: repo.ID, At: when, Detail: d}); err != nil {
				return err
			}
		}
		// Who last pushed the branch, for a pull request it opens (00471).
		if isBranch {
			if err := qs.BranchPushed(ctx, db.BranchPushedParams{RepoID: repo.ID, Ref: branch, After: u.New, Actor: actor,
				Via: pushVia(ev.Via), At: at}); err != nil {
				return err
			}
		}
		if !isBranch || u.New == "" {
			continue
		}
		if actor != nil && !byHagane && u.Old != "" {
			main, err := qs.PushDefaultBranch(ctx, db.PushDefaultBranchParams{RepoID: repo.ID, Branch: branch})
			if err != nil {
				return err
			}
			if main {
				closing = append(closing, func() {
					numbers, err := s.commitsClose(ctx, row, u.Old, u.New)
					if err != nil {
						slog.Warn("refs: reading a push's commits", "repo", row.ID, "err", err)
						return
					}
					if len(numbers) > 0 {
						s.closePushed(ctx, s.store.Queries(), row, *actor, nil, numbers, map[string]any{"commit": u.New}, "push")
					}
				})
			}
		}
		prs, err := qs.PushPulls(ctx, db.PushPullsParams{RepoID: repo.ID, Ref: branch})
		if err != nil {
			return err
		}
		for _, pr := range prs {
			if err := qs.AutoMergeNudge(ctx, db.AutoMergeNudgeParams{RepoID: pr.BaseRepo, At: s.now()}); err != nil {
				return err
			}
			baseKey := RepoKey{ID: pr.BaseRepo.String(), GitdbID: pr.BaseGitdb}
			pull := map[string]any{"number": pr.Number, "head": map[string]any{"ref": pr.HeadRef, "sha": pr.HeadSha},
				"base": map[string]any{"ref": pr.BaseRef, "sha": pr.BaseSha}}
			switch pr.Side {
			case "head":
				if pr.CrossRepo {
					if err := s.mirrorRef(ctx, baseKey, pr.Number, key, pr.BaseSha, u.New); err != nil {
						return err
					}
				}
				pull["head"] = map[string]any{"ref": pr.HeadRef, "sha": u.New, "cross_repo": pr.CrossRepo}
				b, _ := json.Marshal(map[string]any{"pull": pull, "after": u.New, "pusher": pusher})
				moved, err := qs.PullSynchronize(ctx, db.PullSynchronizeParams{IssueID: pr.IssueID, After: u.New, Actor: actor,
					Payload: b, At: at})
				if err != nil {
					return err
				}
				// Who pushed the head (00471), and the approval rules it
				// brings in asking for their reviews.
				if err := qs.PullPushed(ctx, db.PullPushedParams{IssueID: pr.IssueID, Before: pr.HeadSha, After: u.New, Actor: actor,
					Via: pushVia(ev.Via), At: at}); err != nil {
					return err
				}
				if moved {
					asked, err := s.workerRuleRequests(ctx, qs, baseKey, pr.IssueID, pr.BaseRef, pr.BaseSha, u.New, actor)
					if err != nil {
						return err
					}
					for _, r := range asked {
						p := map[string]any{"pull": pull, "approval_rule": r.RuleName, "pusher": pusher}
						if r.Login != "" {
							p["reviewer"] = r.Login
						} else {
							p["team"] = r.Team
						}
						b, _ := json.Marshal(p)
						if err := qs.PushEvent(ctx, db.PushEventParams{RepoID: pr.BaseRepo, Type: "pull.review_requested", Perm: "repo.pulls.read",
							Actor: actor, Payload: b, At: at}); err != nil {
							return err
						}
					}
				}
			case "base":
				if err := qs.PullBaseMoved(ctx, db.PullBaseMovedParams{IssueID: pr.IssueID, After: u.New}); err != nil {
					return err
				}
				if byHagane || pr.HeadSha == "" {
					continue
				}
				view, _, err := s.git.CompareView(AsService(ctx), baseKey, u.New, pr.HeadSha, true, false)
				if err != nil || view.Ahead > 0 {
					continue // the head isn't in the base (or can't be read): still open
				}
				pull["base"] = map[string]any{"ref": pr.BaseRef, "sha": u.New}
				b, _ := json.Marshal(map[string]any{"pull": pull, "outside": true, "pusher": pusher})
				merged, err := qs.PullMergedOutside(ctx, db.PullMergedOutsideParams{IssueID: pr.IssueID, Sha: u.New, Actor: actor,
					Payload: b, At: at})
				if err != nil {
					return err
				}
				if merged && actor != nil {
					closing = append(closing, func() {
						s.closePushed(ctx, s.store.Queries(), row, *actor, &pr.IssueID, []int64{}, map[string]any{"pull": pr.Number}, "push")
					})
				}
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	for _, f := range closing {
		f()
	}
	return nil
}

// pushVia is how a push came, as pull_pushes has it.
func pushVia(via string) string {
	if via == "api" {
		return "api"
	}
	return "git"
}

// pushMaxCommits is how many of a push's commits its payload lists, as
// GitHub's push webhook does.
const pushMaxCommits = 20

// pushCommits adds what a branch push added to its payload, as GitHub's
// push webhook has them: commits (the newest pushMaxCommits, oldest
// first), total_commits, and forced when the old tip is no longer in the
// branch. A new branch's commits are those its repo's HEAD lacks, and
// the first push to an empty repo (every branch is new) lists its history.
// Best effort: when gitdb can't say, the payload goes without them, and
// the feed shows none.
func (s *Server) pushCommits(ctx context.Context, key RepoKey, u RefUpdate, all []RefUpdate, body map[string]any) {
	ctx = AsService(ctx)
	var commits []api.GitCommit
	total := 0
	view, _, err := s.git.CompareView(ctx, key, u.Old, u.New, false, false)
	if u.Old != "" && isNotFound(err) {
		// The old tip is in no ref now, so gitdb won't read it: the push
		// dropped it, which a fast-forward can't. Its commits are those
		// HEAD lacks, as for a new branch.
		body["forced"] = true
		if view, _, err = s.git.CompareView(ctx, key, "", u.New, false, false); err == nil {
			body["commits"], body["total_commits"] = pushPayloadCommits(view.Commits), view.Ahead
		}
		return
	}
	switch {
	case err != nil:
		return
	case u.Old != "" || view.BaseId != view.HeadId || !s.firstPush(ctx, key, all):
		commits, total = view.Commits, view.Ahead
		body["forced"] = u.Old != "" && view.Behind > 0
	default:
		list, next, _, err := s.git.ListCommits(ctx, key, u.New, "", "", pushMaxCommits)
		if err != nil || next != "" {
			return // too long a history to count cheaply
		}
		commits, total = list, len(list)
	}
	body["commits"], body["total_commits"] = pushPayloadCommits(commits), total
}

// pushPayloadCommits is the newest pushMaxCommits of commits (newest
// first, as gitdb lists them) as a push payload has them: oldest first.
func pushPayloadCommits(commits []api.GitCommit) []map[string]any {
	if len(commits) > pushMaxCommits {
		commits = commits[:pushMaxCommits]
	}
	out := make([]map[string]any, 0, len(commits))
	for i := len(commits) - 1; i >= 0; i-- {
		c := commits[i]
		out = append(out, map[string]any{"id": c.Id, "message": c.Subject, "timestamp": c.Committer.Date,
			"author":    map[string]any{"name": c.Author.Name, "email": c.Author.Email},
			"committer": map[string]any{"name": c.Committer.Name, "email": c.Committer.Email}})
	}
	return out
}

// firstPush says whether every branch the repo has came with these
// updates: its first push, whose branch at HEAD brings its whole history.
func (s *Server) firstPush(ctx context.Context, key RepoKey, all []RefUpdate) bool {
	created := map[string]bool{}
	for _, u := range all {
		if u.Old == "" {
			created[strings.TrimPrefix(u.Name, "refs/heads/")] = true
		}
	}
	branches, next, err := s.git.ListBranches(ctx, key, "", 100)
	if err != nil || next != "" {
		return false
	}
	for _, b := range branches {
		if !created[strings.TrimPrefix(b.Name, "refs/heads/")] {
			return false
		}
	}
	return true
}
