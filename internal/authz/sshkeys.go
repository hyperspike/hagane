package authz

import (
	"context"
	"strings"

	authzv1 "github.com/hyperspike/gitdb/api/gen/gitdb/authz/v1"
	hookv1 "github.com/hyperspike/gitdb/api/gen/gitdb/hook/v1"

	"github.com/hyperspike/hagane/internal/rules"
	"github.com/hyperspike/hagane/internal/store/db"
)

// SSH keys (00108). gitdb authenticates a key and names the credential it
// matched; Hagane decides what the key is. A user's key acts as its user,
// on the user's own check. A deploy key belongs to one repo: it reads it,
// pushes to it when it may, never rewrites or deletes the default branch,
// and bypasses no ruleset, like Hagane's own writes acting for no one. A
// key gitdb knows and Hagane doesn't (one a failed request left behind)
// does nothing.

const sshKey = "ssh_key"

// SSH certificates (00179). gitdb checks a certificate against the CAs
// Hagane registered with it, and names the CA's fingerprint as the
// request's subject ("ssh_ca:SHA256:…"). Hagane decides whether that CA
// still vouches for this user on this repo; the user's own check follows.
const sshCert = "ssh_cert"

// checkSSHCert is why a certificate login may not do req, or "".
func (p *Provider) checkSSHCert(ctx context.Context, req *authzv1.CheckRequest) (string, error) {
	fp, ok := strings.CutPrefix(req.GetSubject(), "ssh_ca:")
	if !ok || fp == "" {
		return "this SSH certificate's CA isn't named: gitdb is older than Hagane", nil
	}
	why, err := p.q.GitdbSSHCert(ctx, db.GitdbSSHCertParams{Fingerprint: fp, Principal: req.GetPrincipalId(), Repo: req.GetRepositoryId()})
	if err != nil {
		return "", err
	}
	switch why {
	case "":
		return "", nil
	case "unknown_ca":
		return "this SSH certificate's CA isn't trusted", nil
	case "not_user":
		return "an SSH certificate logs in only people, not bots or agents", nil
	case "other_enterprise":
		return "this SSH certificate's CA is another enterprise's", nil
	case "other_org":
		return "this SSH certificate's CA doesn't reach this repository's organization", nil
	}
	return "this SSH certificate isn't accepted", nil
}

// sshKeyOf is what the SSH key a request or push used is to Hagane.
func (p *Provider) sshKeyOf(ctx context.Context, credential, principal, repo int64) (db.GitdbSSHKeyRow, error) {
	return p.q.GitdbSSHKey(ctx, db.GitdbSSHKeyParams{Credential: credential, Principal: principal, Repo: repo})
}

func (p *Provider) deny(reason string) *authzv1.CheckResponse {
	return &authzv1.CheckResponse{Allow: false, Reason: reason, Ttl: p.allow().GetTtl()}
}

// checkDeployKey decides an operation of a deploy key.
func (p *Provider) checkDeployKey(ctx context.Context, req *authzv1.CheckRequest, k db.GitdbSSHKeyRow) (*authzv1.CheckResponse, error) {
	if !k.RepoOk {
		return p.deny("this deploy key is another repository's"), nil
	}
	if ip := req.GetClientIp(); ip != "" {
		ok, err := p.q.GitdbIPAllows(ctx, db.GitdbIPAllowsParams{Repo: req.GetRepositoryId(), Ip: clientIP(ip)})
		if err != nil {
			return nil, err
		}
		if !ok {
			return p.deny(ipRefused(ip)), nil
		}
	}
	op, ref := req.GetOp(), req.GetRef()
	switch op {
	case authzv1.Op_OP_READ:
		return p.allow(), nil
	case authzv1.Op_OP_WRITE, authzv1.Op_OP_FORCE_PUSH, authzv1.Op_OP_DELETE_REF:
	default:
		return p.deny("a deploy key only clones and pushes"), nil
	}
	switch {
	case !k.Write:
		return p.deny("this deploy key is read-only"), nil
	case strings.HasPrefix(ref, "refs/pull/"):
		return p.deny("refs/pull/ is Hagane's: push your branch, and the pull request follows"), nil
	case op != authzv1.Op_OP_WRITE && ref == heads+k.DefaultBranch:
		return p.deny("the default branch can't be rewritten or deleted"), nil
	}
	rop, ok := p.ruleOp(op)
	if !ok || ref == "" {
		return p.allow(), nil
	}
	sets, repo, err := p.serviceRulesets(ctx, req.GetRepositoryId())
	if err != nil {
		return nil, err
	}
	if blocking, _ := rules.Check(sets, repo, ref, rop, false); len(blocking) > 0 {
		return p.deny(blocking[0].Message()), nil
	}
	return p.allow(), nil
}

// checkDeployPush applies a repo's rulesets to a deploy key's push, as
// checkPush does to a user's, with no bypass and nothing audited.
func (p *Provider) checkDeployPush(ctx context.Context, push *hookv1.Push, objs objects) ([]*hookv1.Rejection, error) {
	sets, repo, err := p.serviceRulesets(ctx, push.GetRepoId())
	if err != nil {
		return nil, err
	}
	c := commitCheck{p: p, push: push, objs: objs, sets: sets, repo: repo}
	var rej []*hookv1.Rejection
	for _, u := range push.GetUpdates() {
		op := rules.Update
		switch {
		case zeroOID(u.GetNewOid()):
			continue
		case zeroOID(u.GetOldOid()):
			op = rules.Create
		}
		if blocking, _ := rules.Check(sets, repo, u.GetRefName(), op, false); len(blocking) > 0 {
			rej = append(rej, &hookv1.Rejection{RefName: u.GetRefName(), Message: blocking[0].Message()})
			continue
		}
		reason, err := c.check(ctx, u, rules.CommitRules)
		if err != nil {
			return nil, err
		}
		if reason != "" {
			rej = append(rej, &hookv1.Rejection{RefName: u.GetRefName(), Message: reason})
		}
	}
	return rej, nil
}

// serviceRulesets are a repo's rulesets for a writer that bypasses none.
func (p *Provider) serviceRulesets(ctx context.Context, repoID int64) ([]rules.Ruleset, rules.Repo, error) {
	rows, err := p.q.GitdbServiceRulesets(ctx, repoID)
	if err != nil {
		return nil, rules.Repo{}, err
	}
	var (
		sets []rules.Ruleset
		repo rules.Repo
	)
	for _, r := range rows {
		rs := rules.Ruleset{ID: r.ID.String(), Name: r.Name, Level: r.Level, Target: r.Target, Enforcement: r.Enforcement,
			RefInclude: r.RefInclude, RefExclude: r.RefExclude, RepoInclude: r.RepoInclude, RepoExclude: r.RepoExclude}
		var ps rules.Params
		rs.Rules, ps = rules.ParseRules(r.Rules)
		rs.SetParams(ps)
		sets = append(sets, rs)
		repo = rules.Repo{Name: r.RepoName, DefaultBranch: r.DefaultBranch}
	}
	return sets, repo, nil
}
