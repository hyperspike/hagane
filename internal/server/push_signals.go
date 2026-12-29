package server

import (
	"bytes"
	"context"
	"log/slog"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Push signals (security-signals.md §2.1, §4.3): what a push that
// committed did that the workflow-* and release-tag-* rules read, from the
// ref stream, once its transaction has committed:
//
//   - workflow.changed, one for each workflow file a branch update adds or
//     changes (actions.WorkflowDirs), with the file's new blob id, so
//     workflow-spray can tell one file pushed to many repos;
//   - tag.moved, for each tag that existed set to another commit, and
//     whether the default branch has that commit.
//
// Hagane's own writes, for no one, are left out: there's no principal to
// count. The reads are gitdb's, and best effort: a push gitdb can't
// compare records nothing.

// workflowChange is a workflow file a branch update added or changed.
type workflowChange struct {
	path, blob, status string
}

// pushSignals records ev's workflow.changed and tag.moved signals, ev's
// pusher being actor.
func (s *Server) pushSignals(ctx context.Context, repo db.PushBeginRow, key RepoKey, ev RefEvent, actor db.PushActorRow) {
	if s.signals == nil {
		return
	}
	ctx = AsService(ctx)
	via := pushVia(ev.Via)
	base := signals.Signal{At: ev.At, EnterpriseID: repo.EnterpriseID, OrgID: &repo.OrgID, RepoID: &repo.ID, PrincipalID: &actor.ID,
		PrincipalKind: actor.Kind, Outcome: signals.Allowed}
	if base.At.IsZero() {
		base.At = s.now()
	}
	if actor.OnBehalfOf != uuid.Nil {
		b := actor.OnBehalfOf
		base.OnBehalfOf = &b
	}
	for _, u := range ev.Updates {
		if u.New == "" {
			continue
		}
		if tag, ok := strings.CutPrefix(u.Name, "refs/tags/"); ok {
			if u.Old == "" || u.Old == u.New {
				continue
			}
			g := base
			g.Class = signals.TagMoved
			g.Detail = map[string]any{"ref": u.Name, "tag": tag, "before": u.Old, "after": u.New, "via": via, "repo": repo.FullName}
			// The default branch is the protected one (handlers' Branch.Protected):
			// a tag moved onto a commit it has is a re-tag of what was released
			// from it; one it hasn't is something else.
			if cv, _, err := s.git.CompareView(ctx, key, "", u.New, false, false); err == nil {
				g.Detail["reachable"] = cv.Ahead == 0
			}
			s.recordSignal(ctx, g)
			continue
		}
		if !strings.HasPrefix(u.Name, "refs/heads/") {
			continue
		}
		changes, err := s.workflowChanges(ctx, key, u, ev.Updates)
		if err != nil {
			slog.Debug("signals: a push's workflow changes", "repo", repo.ID, "ref", u.Name, "err", err)
			continue
		}
		for _, c := range changes {
			g := base
			g.Class = signals.WorkflowChanged
			g.Detail = map[string]any{"ref": u.Name, "path": c.path, "status": c.status, "via": via, "repo": repo.FullName}
			if c.blob != "" {
				g.Detail["blob"] = c.blob
			}
			s.recordSignal(ctx, g)
		}
	}
}

// workflowChanges are the workflow files branch update u adds or changes.
// A new branch is compared with HEAD; a repo's first push, which brings
// its history, adds every workflow file it has.
func (s *Server) workflowChanges(ctx context.Context, key RepoKey, u RefUpdate, all []RefUpdate) ([]workflowChange, error) {
	cv, _, err := s.git.CompareView(ctx, key, u.Old, u.New, false, false)
	if u.Old != "" && isNotFound(err) {
		cv, _, err = s.git.CompareView(ctx, key, "", u.New, false, false) // forced: the old tip is gone
	}
	if err != nil {
		return nil, err
	}
	var out []workflowChange
	if u.Old == "" && cv.BaseId == cv.HeadId {
		if !s.firstPush(ctx, key, all) {
			return nil, nil
		}
		for _, dir := range actions.WorkflowDirs {
			tv, _, err := s.git.TreeView(ctx, key, u.New, dir, "", 200, false)
			if isNotFound(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			for _, e := range tv.Entries {
				if e.Mode != api.TreeEntryModeN040000 && actions.IsWorkflowFile(e.Name) {
					out = append(out, workflowChange{path: e.Path, blob: e.Id, status: string(api.FileStatStatusAdded)})
				}
			}
		}
		return out, nil
	}
	dirs := map[string]bool{}
	for _, f := range cv.Files {
		if f.Status == api.FileStatStatusDeleted || !slices.Contains(actions.WorkflowDirs, path.Dir(f.Path)) || !actions.IsWorkflowFile(f.Path) {
			continue
		}
		out = append(out, workflowChange{path: f.Path, status: string(f.Status)})
		dirs[path.Dir(f.Path)] = true
	}
	// The new blobs, from the directories' trees at the new tip.
	blobs := map[string]string{}
	for dir := range dirs {
		tv, _, err := s.git.TreeView(ctx, key, u.New, dir, "", 200, false)
		if err != nil {
			continue
		}
		for _, e := range tv.Entries {
			blobs[e.Path] = e.Id
		}
	}
	for i := range out {
		out[i].blob = blobs[out[i].path]
	}
	return out, nil
}

// LeakedPush is a push the policy hook refused for live Hagane tokens: by
// gitdb's ids, the first ref refused, and the tokens it found (live or
// not).
type LeakedPush struct {
	Repo, Pusher, ActingFor int64
	Ref                     string
	Tokens                  []LeakedToken
}

// LeakedToken is a Hagane token found in a pushed file.
type LeakedToken struct {
	Hash     [32]byte
	Path     string
	Line     int
	Redacted string
}

// LeakedTokens implements authz.Leaks: a push the policy hook refused for
// live Hagane tokens is a git.refused signal for each live API, bot or
// agent token in it (reason leaked_token), which leaked-token-push raises
// and, enforcing, freezes; and for each live Shared Signals receiver's
// token (leaked_ssf_receiver_id), which it raises and, enforcing,
// revokes. It returns at once; the push doesn't wait.
func (s *Server) LeakedTokens(ctx context.Context, l LeakedPush) {
	if s.signals == nil || len(l.Tokens) == 0 {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if err := s.RecordLeakedTokens(ctx, l); err != nil {
			slog.WarnContext(ctx, "signals: a leaked token push", "err", err)
		}
	}()
}

// RecordLeakedTokens is LeakedTokens, waiting: for tests.
func (s *Server) RecordLeakedTokens(ctx context.Context, l LeakedPush) error {
	if s.signals == nil {
		return nil
	}
	at := s.now()
	qs := s.store.Queries()
	hashes := make([][]byte, len(l.Tokens))
	for i := range l.Tokens {
		hashes[i] = l.Tokens[i].Hash[:]
	}
	live, err := qs.LiveTokenIDs(ctx, hashes)
	if err != nil {
		return err
	}
	receivers, err := qs.LiveSSFReceiverIDs(ctx, hashes)
	if err != nil || len(live)+len(receivers) == 0 {
		return err
	}
	m := signalMapper{qs: qs, repos: map[int64]*db.SignalRepoRow{}, principals: map[[2]int64]*db.SignalPrincipalRow{}}
	repo, err := m.repo(ctx, l.Repo)
	if err != nil || repo == nil {
		return err
	}
	p, err := m.principal(ctx, l.Pusher, l.ActingFor)
	if err != nil {
		return err
	}
	base := signals.Signal{At: at, EnterpriseID: repo.EnterpriseID, OrgID: &repo.OrgID, RepoID: &repo.ID, Class: signals.GitRefused,
		Outcome: signals.Refused}
	if p != nil {
		base.PrincipalID, base.PrincipalKind = &p.ID, p.Kind
		if p.OnBehalfOf != uuid.Nil {
			base.OnBehalfOf = &p.OnBehalfOf
		}
	}
	record := func(hash []byte, key, id string) {
		for _, t := range l.Tokens {
			if !bytes.Equal(t.Hash[:], hash) {
				continue
			}
			g := base
			g.Detail = map[string]any{"reason": signals.LeakedToken, "kind": "push", "service": "receive-pack", "ref": l.Ref,
				"path": t.Path, "line": t.Line, "token": t.Redacted, key: id}
			s.recordSignal(ctx, g)
			return
		}
	}
	for _, c := range live {
		record(c.SecretHash, "leaked_credential_id", c.ID.String())
	}
	for _, r := range receivers {
		// A receiver's token isn't a credential of a principal's: the rule
		// revokes it (detector.respond), and only its own enterprise's.
		if r.EnterpriseID == repo.EnterpriseID {
			record(r.TokenHash, signals.LeakedSSFReceiver, r.ID.String())
		}
	}
	return nil
}
