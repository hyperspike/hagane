package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/actions/jobparser"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Reusable workflows (docs/design/daily-use.md §1): the trigger worker
// expands each job that calls a workflow once its needs have finished, and
// finishes it when the jobs it called have.

// callsAtOnce bounds the calls one pass sees to.
const callsAtOnce = 100

// ExpandCalls sees to the calls that are ready, until none is. One that
// fails for now (gitdb down) is tried again next time.
func (s *Server) ExpandCalls(ctx context.Context, svc *actions.Service) error {
	ctx = AsService(ctx)
	// Finishing a call can ready another, so go round again; a call that
	// can't be moved on isn't tried twice.
	tried := map[string]bool{}
	for {
		rows, err := s.store.Queries().ActionsCalls(ctx, callsAtOnce)
		if err != nil {
			return err
		}
		moved := false
		var errs []error
		for _, r := range rows {
			k := fmt.Sprint(r.What, r.JobID, r.Attempts, r.OwnGroup)
			if tried[k] {
				continue
			}
			tried[k], moved = true, true
			if err := s.expandCall(ctx, svc, r); err != nil {
				errs = append(errs, fmt.Errorf("call %d: %w", r.JobID, err))
			}
		}
		if err := errors.Join(errs...); err != nil || !moved {
			return err
		}
	}
}

func (s *Server) expandCall(ctx context.Context, svc *actions.Service, r db.ActionsCallsRow) error {
	c, err := svc.OpenCall(ctx, r)
	if err != nil {
		return err
	}
	if r.What == "finish" {
		return svc.FinishCall(ctx, c)
	}
	started, err := s.startCall(ctx, svc, c)
	var bad *actions.CallError
	if errors.As(err, &bad) {
		return svc.EndCall(ctx, r.JobID, bad)
	}
	if started {
		slog.InfoContext(ctx, "actions: called a workflow", "repo", r.RepoID, "run", r.RunNumber, "job", r.JobName, "uses", r.Uses)
	}
	return err
}

func (s *Server) startCall(ctx context.Context, svc *actions.Service, c *actions.Call) (bool, error) {
	runs, err := svc.Ready(ctx, c)
	if err != nil {
		return false, err
	}
	if !runs {
		return false, svc.EndCall(ctx, c.JobID, nil)
	}
	w, err := s.calledWorkflow(ctx, c.ActionsCallsRow)
	if err != nil {
		return false, err
	}
	// The rules for the run's ref, as its trigger matched them: a pull
	// request's base.
	ref := c.Ref
	if base := c.BaseRef(); base != "" {
		ref = "refs/heads/" + base
	}
	if c.LockRules, err = s.lockRules(ctx, c.RepoID, c.DefaultBranch, ref); err != nil {
		return false, err
	}
	p, err := actions.PlanCall(c, w)
	if err != nil {
		return false, err
	}
	return svc.StartCall(ctx, c, w, p)
}

// openness orders visibilities, the most open last.
var openness = map[string]int{"private": 0, "internal": 1, "limited": 2, "public": 3}

// calledWorkflow reads the workflow r calls. ./ is the repo and commit the
// workflow holding the call was itself read from. Another repo's must be
// at least as open as the run's repo, whose readers will see its jobs.
func (s *Server) calledWorkflow(ctx context.Context, r db.ActionsCallsRow) (actions.Called, error) {
	if _, err := actions.ParseUses(r.Uses); err != nil {
		return actions.Called{}, actions.CallErrorf("%v", err)
	}
	at, err := s.callFrame(ctx, r)
	if err != nil {
		return actions.Called{}, err
	}
	return s.readCalled(ctx, r.RepoID, r.Visibility, at, r.Uses)
}

// readCalled reads the workflow uses names, for a run of repo (of
// visibility) whose calling workflow was read at at.
func (s *Server) readCalled(ctx context.Context, repo uuid.UUID, visibility string, at callFrame, uses string) (actions.Called, error) {
	u, err := actions.ParseUses(uses)
	if err != nil {
		return actions.Called{}, actions.CallErrorf("%v", err)
	}
	key, ref := at.key, at.ref
	w := actions.Called{Repo: at.repo, Sha: at.sha}
	name := at.name
	if u.Kind == jobparser.UsesKindLocalCrossRepo {
		src, err := s.store.Queries().ActionsCalledRepo(ctx, db.ActionsCalledRepoParams{Repo: repo, Owner: u.Owner, Name: u.Repo})
		if err != nil {
			return actions.Called{}, err
		}
		// One answer for a repo that isn't there and one that's hidden.
		hidden := actions.CallErrorf("uses: %s: there's no repository %s/%s whose workflows this one may call (another repository's must be at least as visible as this one, and not private)",
			uses, u.Owner, u.Repo)
		if len(src) == 0 {
			return actions.Called{}, hidden
		}
		t := src[0]
		if t.ID != repo && t.ID != at.repo && (t.Visibility == "private" || openness[t.Visibility] < openness[visibility]) {
			return actions.Called{}, hidden
		}
		key, name = RepoKey{ID: t.ID.String(), GitdbID: t.GitdbID}, t.Owner+"/"+t.Name
		w.Repo = t.ID
		if w.Sha, ref, err = s.workflowRef(ctx, key, u.Ref); err != nil {
			return actions.Called{}, err
		}
		if w.Sha == "" {
			return actions.Called{}, actions.CallErrorf("uses: %s: %s has no branch, tag or commit %s", uses, name, u.Ref)
		}
	}
	w.Ref = name + "/" + u.Path + "@" + ref
	body, _, _, err := s.git.RawBlob(ctx, key, w.Sha, u.Path)
	if isNotFound(err) {
		return actions.Called{}, actions.CallErrorf("uses: %s: there's no %s in %s at %s", uses, u.Path, name, ref)
	}
	if err != nil {
		return actions.Called{}, err
	}
	if w.Body, err = io.ReadAll(io.LimitReader(body, actions.MaxWorkflowSize+1)); err != nil {
		return actions.Called{}, err
	}
	if len(w.Body) > actions.MaxWorkflowSize {
		return actions.Called{}, actions.CallErrorf("uses: %s is over 256 KiB", uses)
	}
	w.Path = u.Path
	if w.Lock, err = s.readLockfile(ctx, key, w.Sha, path.Join(path.Dir(u.Path), actions.LockfileName)); err != nil {
		return actions.Called{}, err
	}
	return w, nil
}

// callFrame is where the workflow holding a call was read from.
type callFrame struct {
	repo           uuid.UUID
	key            RepoKey
	name, sha, ref string
}

func (s *Server) callFrame(ctx context.Context, r db.ActionsCallsRow) (callFrame, error) {
	own := callFrame{repo: r.RepoID, key: RepoKey{ID: r.RepoID.String(), GitdbID: r.GitdbID}, name: r.OrgLogin + "/" + r.RepoName,
		sha: r.RunSourceSha, ref: r.Ref}
	if r.Trust == "default" || r.Trust == "agent" {
		own.ref = "refs/heads/" + r.DefaultBranch
	}
	p := db.ActionsCalledRepoParams{Repo: r.RepoID}
	of := r.WorkflowRef
	switch {
	case r.SourceRepo != uuid.Nil:
		if r.SourceRepo == r.RepoID {
			own.sha = r.SourceSha
			_, own.ref, _ = strings.Cut(of, "@")
			return own, nil
		}
		p.ID = &r.SourceRepo
	case strings.HasPrefix(r.Workflow, "."):
		return own, nil
	default: // a required workflow: OWNER/REPO/PATH@REF
		of = r.Workflow
		parts := strings.SplitN(of, "/", 3)
		if len(parts) < 3 {
			return own, nil
		}
		p.Owner, p.Name = parts[0], parts[1]
	}
	src, err := s.store.Queries().ActionsCalledRepo(ctx, p)
	if err != nil {
		return callFrame{}, err
	}
	if len(src) == 0 {
		return callFrame{}, actions.CallErrorf("the repository of %s is gone", of)
	}
	f := callFrame{repo: src[0].ID, key: RepoKey{ID: src[0].ID.String(), GitdbID: src[0].GitdbID}, name: src[0].Owner + "/" + src[0].Name,
		sha: r.SourceSha}
	if r.SourceRepo == uuid.Nil {
		f.sha = r.RunSourceSha
	}
	_, f.ref, _ = strings.Cut(of, "@")
	return f, nil
}

// workflowRef resolves a uses: ref, a tag before a branch of the same
// name, as on GitHub: its commit ("" when there's none) and its full name.
func (s *Server) workflowRef(ctx context.Context, key RepoKey, ref string) (sha, full string, err error) {
	if commitID.MatchString(ref) {
		sha, ok, err := s.git.ResolveCommit(ctx, key, ref)
		if err != nil || !ok {
			return "", ref, err
		}
		return sha, ref, nil
	}
	names := []string{"refs/tags/" + ref, "refs/heads/" + ref}
	if strings.HasPrefix(ref, "refs/heads/") || strings.HasPrefix(ref, "refs/tags/") {
		names = []string{ref}
	}
	for _, n := range names {
		c, ok, err := s.git.ResolveCommit(ctx, key, n)
		if err != nil {
			return "", "", err
		}
		if ok {
			return c, n, nil
		}
	}
	return "", ref, nil
}
