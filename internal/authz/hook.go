package authz

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	hookv1 "github.com/hyperspike/gitdb/api/gen/gitdb/hook/v1"

	"github.com/hyperspike/hagane/internal/rules"
	"github.com/hyperspike/hagane/internal/signing"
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
		if reason, err := c.check(ctx, u, rules.CommitRules); err != nil {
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
		reason, err := c.check(ctx, u, []string{rules.RequiredSignatures})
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
}

// check applies the commit rules in want to what an update brings onto
// its ref: every commit from its new tip that the ref didn't have, the
// push's own and those already in the repo alike (a branch moved to
// another's commits is checked as a push of them would be). It says why
// the update is refused, or "".
func (c commitCheck) check(ctx context.Context, u *hookv1.RefUpdate, want []string) (string, error) {
	hits := map[string][2][]rules.Hit{}
	var need []string
	for _, rule := range want {
		b, e := rules.CommitHitsFor(c.sets, c.repo, u.GetRefName(), c.agent, rule)
		if len(b) > 0 || len(e) > 0 {
			hits[rule] = [2][]rules.Hit{b, e}
			need = append(need, rule)
		}
	}
	if len(need) == 0 {
		return "", nil
	}
	whys, err := c.walk(ctx, u, need)
	if err != nil {
		return "", err
	}
	var refuse []string
	for _, rule := range need {
		why := whys[rule]
		if why == "" {
			continue
		}
		h := hits[rule]
		if c.auditAs != 0 {
			if err := c.p.auditEvaluated(ctx, c.auditAs, c.push.GetRepoId(), "update", u.GetRefName(), h[1]); err != nil {
				return "", err
			}
		}
		if len(h[0]) > 0 {
			refuse = append(refuse, h[0][0].Message()+" ("+why+")")
		}
	}
	return strings.Join(refuse, "; "), nil
}

// maxWalk caps the commits a hook reads for one update.
const maxWalk = 5000

// walk walks the commits an update brings onto its ref, newest first, and
// says for each rule in need why the first offending commit offends, or
// nothing when none does. It stops at the old tip and at what the ref
// already had (an ancestor of the old tip), or for a new branch at what the
// default branch has. A push's own commits are never ancestors, so only
// commits already in the repo are asked about.
func (c commitCheck) walk(ctx context.Context, u *hookv1.RefUpdate, need []string) (map[string]string, error) {
	whys := map[string]string{}
	all := func(why string) map[string]string {
		for _, r := range need {
			whys[r] = why
		}
		return whys
	}
	hp := c.p.history.Load()
	if hp == nil {
		return all("nothing to check its commits with"), nil
	}
	h := *hp
	repo := c.push.GetRepoId()
	stop := u.GetOldOid()
	if zeroOID(stop) {
		stop = ""
		if def := "refs/heads/" + c.repo.DefaultBranch; c.repo.DefaultBranch != "" && u.GetRefName() != def {
			tip, ok, err := h.BranchTip(ctx, repo, c.repo.DefaultBranch)
			if err != nil {
				return nil, err
			}
			if ok {
				stop = tip
			}
		}
	}
	fresh, err := c.objs.newCommits()
	if err != nil {
		return nil, err
	}
	linear, signed := slices.Contains(need, rules.RequiredLinearHistory), slices.Contains(need, rules.RequiredSignatures)
	var forge []signing.Key
	if signed {
		if forge, err = c.p.forgeKeys(ctx, h); err != nil {
			return nil, err
		}
	}
	lookup := func(ids []string) ([]signing.Owned, error) {
		rows, err := c.p.q.GitdbCommitKeysFor(ctx, db.GitdbCommitKeysForParams{GitdbRepo: repo, Ids: ids})
		if err != nil {
			return nil, err
		}
		out := make([]signing.Owned, len(rows))
		for i, r := range rows {
			out[i] = signing.Owned{Key: signing.Key{Kind: r.Kind, Fingerprint: r.Fingerprint, KeyIDs: ids, Public: r.PublicKey},
				Login: r.Login, Emails: r.Emails, Confirmed: r.Confirmed}
		}
		return out, nil
	}
	sha256 := c.push.GetObjectFormat() == "sha256"
	seen, todo := map[string]bool{}, []string{u.GetNewOid()}
	for len(todo) > 0 && (linear && whys[rules.RequiredLinearHistory] == "" || signed && whys[rules.RequiredSignatures] == "") {
		oid := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if seen[oid] || oid == stop {
			continue
		}
		seen[oid] = true
		if !fresh[oid] && stop != "" {
			had, err := h.IsAncestor(ctx, repo, oid, stop)
			if err != nil {
				return nil, err
			}
			if had {
				continue
			}
		}
		if len(seen) > maxWalk {
			return all("more than " + strconv.Itoa(maxWalk) + " commits to check: push them in smaller steps"), nil
		}
		raw, err := c.objs.read(oid)
		if err != nil {
			return nil, err
		}
		short := oid[:min(12, len(oid))]
		ps := commitParents(raw)
		if linear && len(ps) > 1 && whys[rules.RequiredLinearHistory] == "" {
			whys[rules.RequiredLinearHistory] = short + " is a merge"
		}
		if signed && whys[rules.RequiredSignatures] == "" {
			sig, payload := signing.SplitCommit(raw, sha256)
			res, err := signing.Check(sig, payload, forge, lookup, time.Now())
			if err != nil {
				return nil, err
			}
			if !res.Verified {
				whys[rules.RequiredSignatures] = short + " isn't verified: " + strings.ReplaceAll(res.Reason, "_", " ")
				if res.Reason == "unconfirmed_key" {
					whys[rules.RequiredSignatures] += " (" + res.Signer + " must confirm it under Settings, SSH and GPG keys)"
				}
			}
		}
		todo = append(todo, ps...)
	}
	return whys, nil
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
