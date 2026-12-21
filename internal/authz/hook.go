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
// asks for no objects, and answers with its verdict.
func (h *Hook) Check(stream grpc.BidiStreamingServer[hookv1.CheckRequest, hookv1.CheckResponse]) error {
	msg, err := stream.Recv()
	if err != nil {
		return err
	}
	push := msg.GetPush()
	if push == nil {
		return status.Error(codes.InvalidArgument, "the first message must be the push")
	}
	rej, err := h.p.checkPush(stream.Context(), push)
	if err != nil {
		slog.Error("authz: policy hook", "err", err)
		return status.Error(codes.Unavailable, "the policy hook is unavailable")
	}
	return stream.Send(&hookv1.CheckResponse{Msg: &hookv1.CheckResponse_Verdict{Verdict: &hookv1.Verdict{Rejections: rej}}})
}

func zeroOID(oid string) bool {
	return strings.Trim(oid, "0") == ""
}

func (p *Provider) checkPush(ctx context.Context, push *hookv1.Push) ([]*hookv1.Rejection, error) {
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
		}
	}
	return rej, nil
}
