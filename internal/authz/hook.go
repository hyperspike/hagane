package authz

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	hookv1 "github.com/hyperspike/gitdb/api/gen/gitdb/hook/v1"

	"github.com/hyperspike/hagane/internal/agenthide"
	"github.com/hyperspike/hagane/internal/orgstorage"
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
	objs := &streamObjects{stream: stream}
	rej, err := h.p.checkPush(stream.Context(), push, objs)
	if err == nil {
		rej, err = h.p.scanSecrets(stream.Context(), push, objs, rej)
	}
	if err == nil {
		rej, err = h.p.checkStorage(stream.Context(), push, rej)
	}
	if err != nil {
		slog.Error("authz: policy hook", "err", err)
		return status.Error(codes.Unavailable, "the policy hook is unavailable")
	}
	return stream.Send(&hookv1.CheckResponse{Msg: &hookv1.CheckResponse_Verdict{Verdict: &hookv1.Verdict{Rejections: rej}}})
}

// checkStorage refuses every update but a delete when the repo's org is
// at its storage limit (docs/design/org-quotas-and-health.md), so that a
// push can still free space. Hagane's own writes (merges, the web editor)
// aren't held.
func (p *Provider) checkStorage(ctx context.Context, push *hookv1.Push, rej []*hookv1.Rejection) ([]*hookv1.Rejection, error) {
	who := push.GetPusherId()
	if who == 0 || who == p.forge.Load() {
		return rej, nil
	}
	refused := map[string]bool{}
	for _, r := range rej {
		refused[r.GetRefName()] = true
	}
	var msg string
	for _, u := range push.GetUpdates() {
		if zeroOID(u.GetNewOid()) || refused[u.GetRefName()] {
			continue
		}
		if msg == "" {
			st, err := p.q.GitdbOrgStorageState(ctx, db.GitdbOrgStorageStateParams{InstanceQuota: p.opt.OrgStorageQuota, Repo: push.GetRepoId()})
			if errors.Is(err, pgx.ErrNoRows) {
				return rej, nil
			}
			if err != nil {
				return nil, err
			}
			if !orgstorage.Refuses(st.Used, st.Quota, 0) {
				return rej, nil
			}
			msg = orgstorage.Message(st.Used, st.Quota)
		}
		rej = append(rej, &hookv1.Rejection{RefName: u.GetRefName(), Message: msg})
	}
	return rej, nil
}

func zeroOID(oid string) bool {
	return strings.Trim(oid, "0") == ""
}

func (p *Provider) checkPush(ctx context.Context, push *hookv1.Push, objs objects) ([]*hookv1.Rejection, error) {
	who := push.GetPusherId()
	if who == 0 {
		return nil, nil
	}
	if push.GetAuthMethod() == sshKey {
		k, err := p.sshKeyOf(ctx, push.GetCredentialId(), who, push.GetRepoId())
		if err != nil {
			return nil, err
		}
		switch k.Kind {
		case "deploy":
			return p.checkDeployPush(ctx, push, objs)
		case "user":
		default:
			return nil, nil // Check refused it already
		}
	}
	if who == p.forge.Load() {
		// History that is being imported was written before the repo's
		// rules, and can't be signed now. Nobody but Hagane writes to such
		// a repo, and what is pushed once it opens is checked.
		importing, err := p.q.GitdbImporting(ctx, push.GetRepoId())
		if err != nil || importing {
			return nil, err
		}
		return p.checkForgeWrite(ctx, push, objs)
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
		sets, repo, err := p.rulesets(ctx, who, push.GetRepoId(), row)
		if err != nil {
			return nil, err
		}
		c := commitCheck{p: p, push: push, objs: objs, sets: sets, repo: repo, agent: row.Kind == "agent", auditAs: who}
		if c.hidden, err = p.agentHidden(ctx, who, push.GetRepoId()); err != nil {
			return nil, err
		}
		if reason, err := c.check(ctx, u, rules.CommitRules); err != nil {
			return nil, err
		} else if reason != "" {
			rej = append(rej, &hookv1.Rejection{RefName: u.GetRefName(), Message: reason})
		} else if reason, err := c.checkHidden(ctx, u); err != nil {
			return nil, err
		} else if reason != "" {
			rej = append(rej, &hookv1.Rejection{RefName: u.GetRefName(), Message: reason})
		}
	}
	return rej, nil
}

// checkForgeWrite checks what Hagane's own writes bring onto a branch
// against required_signatures. Hagane applied every other rule before
// asking gitdb; this one only the written commits show, as gitdb signs
// them when it writes them. Acting for a user, the user's bypass counts;
// acting for no one, nobody bypasses.
func (p *Provider) checkForgeWrite(ctx context.Context, push *hookv1.Push, objs objects) ([]*hookv1.Rejection, error) {
	c := commitCheck{p: p, push: push, objs: objs}
	if actor := push.GetActingForId(); actor != 0 {
		row, err := p.q.GitdbCheck(ctx, db.GitdbCheckParams{Principal: actor, Repo: push.GetRepoId()})
		if err != nil {
			return nil, err
		}
		if !row.Known || !row.RepoFound {
			return nil, nil
		}
		if c.sets, c.repo, err = p.rulesets(ctx, actor, push.GetRepoId(), row); err != nil {
			return nil, err
		}
		c.agent, c.auditAs = row.Kind == "agent", actor
		if c.hidden, err = p.agentHidden(ctx, actor, push.GetRepoId()); err != nil {
			return nil, err
		}
	} else {
		var err error
		if c.sets, c.repo, err = p.serviceRulesets(ctx, push.GetRepoId()); err != nil {
			return nil, err
		}
	}
	var rej []*hookv1.Rejection
	for _, u := range push.GetUpdates() {
		if zeroOID(u.GetNewOid()) {
			continue
		}
		reason, err := c.check(ctx, u, forgeRules(c.repo, u))
		if err == nil && reason == "" {
			reason, err = c.checkHidden(ctx, u)
		}
		if err != nil {
			return nil, err
		}
		if reason != "" {
			rej = append(rej, &hookv1.Rejection{RefName: u.GetRefName(), Message: reason})
		}
	}
	return rej, nil
}

// commitCheck applies commit rules to a push's updates.
type commitCheck struct {
	p     *Provider
	push  *hookv1.Push
	objs  objects
	sets  []rules.Ruleset
	repo  rules.Repo
	agent bool
	// auditAs is who evaluate-mode hits are audited for; 0 audits none
	// (Hagane's own writes, for no one).
	auditAs int64
	// hidden is what the repo hides from the agent pushing (or that
	// Hagane writes for); nil for anyone else.
	hidden *agenthide.Matcher
}

// objects reads the push's objects from gitdb.
type objects interface {
	// newCommits are the commits the push adds.
	newCommits() (map[string]bool, error)
	// read reads a commit object, from the quarantine or the repo; nil
	// when it's missing.
	read(oid string) ([]byte, error)
	// newBlobs are the blobs the push adds, each with the first path it
	// was reached at.
	newBlobs() ([]newBlob, error)
	// readPrefix reads at most max bytes of an object.
	readPrefix(oid string, max int64) ([]byte, error)
	// sizeOf is an object's size, without its content.
	sizeOf(oid string) (int64, error)
}

// newBlob is a blob a push adds.
type newBlob struct {
	oid, path string
	size      int64
}

// streamObjects asks for objects over the hook's stream, one request at a
// time, as the protocol has it; the new commits are listed once a push.
type streamObjects struct {
	stream grpc.BidiStreamingServer[hookv1.CheckRequest, hookv1.CheckResponse]
	fresh  map[string]bool
	blobs  []newBlob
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
			switch ob.GetType() {
			case "commit":
				o.fresh[ob.GetOid()] = true
			case "blob":
				o.blobs = append(o.blobs, newBlob{oid: ob.GetOid(), path: ob.GetPath(), size: ob.GetSize()})
			}
		}
		if page.GetLast() {
			return o.fresh, nil
		}
	}
}

func (o *streamObjects) newBlobs() ([]newBlob, error) {
	if _, err := o.newCommits(); err != nil {
		return nil, err
	}
	return o.blobs, nil
}

func (o *streamObjects) read(oid string) ([]byte, error) { return o.readPrefix(oid, 0) }

func (o *streamObjects) readPrefix(oid string, max int64) ([]byte, error) {
	if err := o.stream.Send(&hookv1.CheckResponse{Msg: &hookv1.CheckResponse_ReadObject{ReadObject: &hookv1.ReadObject{Oid: oid, MaxBytes: max}}}); err != nil {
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
	return data, nil
}

func (o *streamObjects) sizeOf(oid string) (int64, error) {
	if err := o.stream.Send(&hookv1.CheckResponse{Msg: &hookv1.CheckResponse_ReadObject{ReadObject: &hookv1.ReadObject{Oid: oid, MaxBytes: 1}}}); err != nil {
		return 0, err
	}
	var size int64
	for first := true; ; first = false {
		m, err := o.stream.Recv()
		if err != nil {
			return 0, err
		}
		c := m.GetObject()
		if c == nil {
			return 0, status.Error(codes.InvalidArgument, "expected an object")
		}
		if first {
			size = c.GetSize()
		}
		if c.GetMissing() || c.GetLast() {
			return size, nil
		}
	}
}

// forgeRules are the commit rules Hagane's own write to a ref meets: those
// it didn't apply itself before asking gitdb, required_signatures and the
// push rules. Creating a repo's default branch (a new repo's first commit,
// from auto_init or a template) meets only required_signatures: it is the
// repo's creation, which the rules of who may create repos govern.
func forgeRules(repo rules.Repo, u *hookv1.RefUpdate) []string {
	if zeroOID(u.GetOldOid()) && repo.DefaultBranch != "" && u.GetRefName() == "refs/heads/"+repo.DefaultBranch {
		return []string{rules.RequiredSignatures}
	}
	return append([]string{rules.RequiredSignatures}, rules.PushRules...)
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
