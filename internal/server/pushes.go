package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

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
	var actor *uuid.UUID
	pusher := map[string]any{"login": "", "kind": ""}
	acts, err := qs.PushActor(ctx, db.PushActorParams{Principal: ev.Principal, ActingFor: ev.ActingFor})
	if err != nil {
		return err
	}
	if len(acts) > 0 {
		a := acts[0]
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
		payload, _ := json.Marshal(map[string]any{"ref": u.Name, "before": u.Old, "after": u.New, "via": ev.Via,
			"repository": map[string]any{"id": repo.ID, "full_name": repo.FullName}, "pusher": pusher})
		if err := qs.PushEvent(ctx, db.PushEventParams{RepoID: repo.ID, Type: typ, Perm: "repo.contents.read", Actor: actor,
			Payload: payload, At: at}); err != nil {
			return err
		}
		if !isBranch || u.New == "" {
			continue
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
					if err := s.mirrorRef(ctx, baseKey, pr.Number, key, u.New); err != nil {
						return err
					}
				}
				pull["head"] = map[string]any{"ref": pr.HeadRef, "sha": u.New, "cross_repo": pr.CrossRepo}
				b, _ := json.Marshal(map[string]any{"pull": pull, "after": u.New, "pusher": pusher})
				if _, err := qs.PullSynchronize(ctx, db.PullSynchronizeParams{IssueID: pr.IssueID, After: u.New, Actor: actor,
					Payload: b, At: at}); err != nil {
					return err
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
				if _, err := qs.PullMergedOutside(ctx, db.PullMergedOutsideParams{IssueID: pr.IssueID, Sha: u.New, Actor: actor,
					Payload: b, At: at}); err != nil {
					return err
				}
			}
		}
	}
	return tx.Commit(ctx)
}
