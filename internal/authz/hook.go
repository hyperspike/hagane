package authz

import (
	"context"
	"log/slog"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	hookv1 "github.com/hyperspike/gitdb/api/gen/gitdb/hook/v1"

	"github.com/hyperspike/hagane/internal/rules"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Hook is gitdb's policy hook (gitdb.hook.v1.PolicyHookService), served
// beside the AuthzProvider. gitdb runs it on every push and API write,
// before it commits, with each ref's old and new ids: where Check sees
// only "a write", the hook sees a create (no old id) or an update, so
// rulesets' creation and update rules apply exactly. Deletes and
// force-pushes stay with Check, which gitdb asks about them by name.
//
// Hagane's own API writes (the forge account, acting for a user or not)
// are skipped: Hagane applied the rules before asking gitdb.
type Hook struct {
	hookv1.UnimplementedPolicyHookServiceServer
	p *Provider
}

// RegisterHook adds the policy hook to s. Set Options.PolicyHook once
// gitdb's policy_hook_addr names it.
func (p *Provider) RegisterHook(s *grpc.Server) {
	hookv1.RegisterPolicyHookServiceServer(s, &Hook{p: p})
}

// Check implements hookv1.PolicyHookServiceServer: it reads the push,
// reads the new commits only when a commit rule applies to a ref, and
// answers with its verdict.
func (h *Hook) Check(stream grpc.BidiStreamingServer[hookv1.CheckRequest, hookv1.CheckResponse]) error {
	msg, err := stream.Recv()
	if err != nil {
		return err
	}
	push := msg.GetPush()
	if push == nil {
		return status.Error(codes.InvalidArgument, "the first message must be the push")
	}
	rej, err := h.p.checkPush(stream.Context(), push, &streamObjects{stream: stream})
	if err != nil {
		slog.Error("authz: policy hook", "err", err)
		return status.Error(codes.Unavailable, "the policy hook is unavailable")
	}
	return stream.Send(&hookv1.CheckResponse{Msg: &hookv1.CheckResponse_Verdict{Verdict: &hookv1.Verdict{Rejections: rej}}})
}

func zeroOID(oid string) bool {
	return strings.Trim(oid, "0") == ""
}

func (p *Provider) checkPush(ctx context.Context, push *hookv1.Push, objs objects) ([]*hookv1.Rejection, error) {
	who := push.GetPusherId()
	if who == 0 || who == p.forge.Load() {
		return nil, nil
	}
	row, err := p.q.GitdbCheck(ctx, db.GitdbCheckParams{Principal: who, Repo: push.GetRepoId()})
	if err != nil {
		return nil, err
	}
	if !row.Known || !row.RepoFound {
		return nil, nil // Check refused it already
	}
	var rej []*hookv1.Rejection
	for _, u := range push.GetUpdates() {
		var op rules.Op
		switch {
		case zeroOID(u.GetNewOid()):
			continue // a delete: Check's DELETE_REF
		case zeroOID(u.GetOldOid()):
			op = rules.Create
		default:
			op = rules.Update
		}
		ok, reason, err := p.decideRules(ctx, who, push.GetRepoId(), u.GetRefName(), op, row)
		if err != nil {
			return nil, err
		}
		if !ok {
			rej = append(rej, &hookv1.Rejection{RefName: u.GetRefName(), Message: reason})
			continue
		}
		if reason, err := p.checkCommits(ctx, push, u, row, objs); err != nil {
			return nil, err
		} else if reason != "" {
			rej = append(rej, &hookv1.Rejection{RefName: u.GetRefName(), Message: reason})
		}
	}
	return rej, nil
}

// checkCommits applies the commit rules (required_linear_history) to what
// an update adds: the push's new commits reachable from its new id. Rules
// don't read commits that are already in the repo, so moving a branch to
// one of them is left to the ref rules.
func (p *Provider) checkCommits(ctx context.Context, push *hookv1.Push, u *hookv1.RefUpdate, row db.GitdbCheckRow, objs objects) (string, error) {
	sets, repo, err := p.rulesets(ctx, push.GetPusherId(), push.GetRepoId(), row)
	if err != nil || len(sets) == 0 {
		return "", err
	}
	blocking, evaluated := rules.CommitHits(sets, repo, u.GetRefName(), row.Kind == "agent")
	if len(blocking) == 0 && len(evaluated) == 0 {
		return "", nil
	}
	merge, err := firstMerge(objs, u.GetNewOid())
	if err != nil || merge == "" {
		return "", err
	}
	if err := p.auditEvaluated(ctx, push.GetPusherId(), push.GetRepoId(), "update", u.GetRefName(), evaluated); err != nil {
		return "", err
	}
	if len(blocking) == 0 {
		return "", nil
	}
	return blocking[0].Message() + " (" + merge[:min(12, len(merge))] + " is a merge)", nil
}

// objects reads the push's objects from gitdb.
type objects interface {
	// newCommits are the commits the push adds.
	newCommits() (map[string]bool, error)
	// parents reads a commit's parent ids.
	parents(oid string) ([]string, error)
}

// firstMerge walks the new commits from tip: the first with two or more
// parents, or "" when there's none.
func firstMerge(objs objects, tip string) (string, error) {
	fresh, err := objs.newCommits()
	if err != nil {
		return "", err
	}
	seen, todo := map[string]bool{}, []string{tip}
	for len(todo) > 0 {
		oid := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if seen[oid] || !fresh[oid] {
			continue
		}
		seen[oid] = true
		ps, err := objs.parents(oid)
		if err != nil {
			return "", err
		}
		if len(ps) > 1 {
			return oid, nil
		}
		todo = append(todo, ps...)
	}
	return "", nil
}

// streamObjects asks for objects over the hook's stream, one request at a
// time, as the protocol has it; the new commits are listed once a push.
type streamObjects struct {
	stream grpc.BidiStreamingServer[hookv1.CheckRequest, hookv1.CheckResponse]
	fresh  map[string]bool
}

func (o *streamObjects) newCommits() (map[string]bool, error) {
	if o.fresh != nil {
		return o.fresh, nil
	}
	if err := o.stream.Send(&hookv1.CheckResponse{Msg: &hookv1.CheckResponse_ListNewObjects{ListNewObjects: &hookv1.ListNewObjects{}}}); err != nil {
		return nil, err
	}
	o.fresh = map[string]bool{}
	for {
		m, err := o.stream.Recv()
		if err != nil {
			return nil, err
		}
		page := m.GetNewObjects()
		if page == nil {
			return nil, status.Error(codes.InvalidArgument, "expected new objects")
		}
		for _, ob := range page.GetObjects() {
			if ob.GetType() == "commit" {
				o.fresh[ob.GetOid()] = true
			}
		}
		if page.GetLast() {
			return o.fresh, nil
		}
	}
}

func (o *streamObjects) parents(oid string) ([]string, error) {
	if err := o.stream.Send(&hookv1.CheckResponse{Msg: &hookv1.CheckResponse_ReadObject{ReadObject: &hookv1.ReadObject{Oid: oid}}}); err != nil {
		return nil, err
	}
	var data []byte
	for {
		m, err := o.stream.Recv()
		if err != nil {
			return nil, err
		}
		c := m.GetObject()
		if c == nil {
			return nil, status.Error(codes.InvalidArgument, "expected an object")
		}
		if c.GetMissing() {
			return nil, nil
		}
		data = append(data, c.GetData()...)
		if c.GetLast() {
			break
		}
	}
	return commitParents(data), nil
}

// commitParents reads the parent lines of a commit object's header.
func commitParents(data []byte) []string {
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" {
			break // the end of the header
		}
		if oid, ok := strings.CutPrefix(line, "parent "); ok {
			out = append(out, oid)
		}
	}
	return out
}
