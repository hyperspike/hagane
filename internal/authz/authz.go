// Package authz is Hagane's gitdb AuthzProvider (gitdb.authz.v1): gitdb's
// router asks it, on git transport and on gitdb's public API, whether a
// principal may read, push, force-push, delete a ref or administer a repo.
// Hagane is the single source of authorization, so gitdb's own grants
// count for nothing.
//
// Decisions use the same permission functions as Hagane's API
// (hagane_principal_repo_perms), keyed by gitdb's principal and repo ids.
// Credential scope is gitdb's to enforce: gitdb credentials and
// Hagane-issued tokens carry their own. Answers are cached by gitdb for
// TTL; Watch tells gitdb at once when a membership, grant, role or repo
// changes (NOTIFY hagane_authz, from the database's triggers). Writes are
// re-checked uncached by gitdb right before they commit.
package authz

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"

	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	authzv1 "github.com/hyperspike/gitdb/api/gen/gitdb/authz/v1"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/hyperspike/hagane/internal/agenthide"
	"github.com/hyperspike/hagane/internal/rules"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/signing"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Options configure the provider.
type Options struct {
	// ForgeID is Hagane's own gitdb service account. It may do anything on
	// its own account (Hagane authorized the request already); acting for
	// a user, it gets what that user would.
	ForgeID int64
	// TTL is how long gitdb may reuse an answer (default 1m; gitdb caps it).
	TTL time.Duration
	// PolicyHook says gitdb runs this provider's policy hook (its
	// policy_hook_addr names Hagane): Check then leaves creation and update
	// rules to the hook, which can tell the two apart. Set it only when
	// that is so, or those rules go unenforced over git.
	PolicyHook bool
	// Refusing, when set, says whether writes over git are refused just
	// now, and why (maintenance mode): then every operation but a read is,
	// Hagane's own included. On each change of answer the caller sends
	// NOTIFY hagane_authz {"all":true}, so gitdb asks again.
	Refusing func() (string, bool)
	// OrgStorageQuota is the instance's default org storage limit
	// (HAGANE_ORG_STORAGE_QUOTA), 0 for none: the policy hook refuses
	// pushes to a full org.
	OrgStorageQuota int64
}

// Provider implements authzv1.AuthzProviderServiceServer.
type Provider struct {
	authzv1.UnimplementedAuthzProviderServiceServer
	pool *pgxpool.Pool
	q    *db.Queries
	opt  Options

	forge   atomic.Int64
	history atomic.Pointer[History]
	lfs     atomic.Pointer[LFS]
	inline  atomic.Pointer[InLine]
	leaks   atomic.Pointer[Leaks]

	mu       sync.Mutex
	watchers map[chan *authzv1.Invalidation]struct{}
}

// SetForge sets the forge's gitdb id, for when it is learned after New.
func (p *Provider) SetForge(id int64) { p.forge.Store(id) }

// History answers the policy hook's questions about what a repo already
// has, through gitdb's public API (a push's own commits are in quarantine,
// which only the hook's stream reads). repo is gitdb's id.
type History interface {
	IsAncestor(ctx context.Context, repo int64, ancestor, descendant string) (bool, error)
	BranchTip(ctx context.Context, repo int64, branch string) (string, bool, error)
	// ForgeKeys are gitdb's signing keys, for required_signatures.
	ForgeKeys(ctx context.Context) ([]signing.ForgeKey, error)
}

// forgeKeys are gitdb's signing keys as verification keys.
func (p *Provider) forgeKeys(ctx context.Context, h History) ([]signing.Key, error) {
	fks, err := h.ForgeKeys(ctx)
	if err != nil {
		return nil, err
	}
	var out []signing.Key
	for _, f := range fks {
		ks, err := f.Keys()
		if err != nil {
			return nil, err
		}
		out = append(out, ks...)
	}
	return out, nil
}

// SetHistory sets where the hook reads a repo's history; without one,
// commit rules (required_linear_history) refuse every update they apply
// to, as nothing can be checked.
func (p *Provider) SetHistory(h History) { p.history.Store(&h) }

// New returns a provider on pool (connected as hagane_app).
func New(pool *pgxpool.Pool, opt Options) *Provider {
	if opt.TTL <= 0 {
		opt.TTL = time.Minute
	}
	p := &Provider{pool: pool, q: db.New(pool), opt: opt, watchers: map[chan *authzv1.Invalidation]struct{}{}}
	p.forge.Store(opt.ForgeID)
	return p
}

// Register adds the service to s.
func (p *Provider) Register(s *grpc.Server) { authzv1.RegisterAuthzProviderServiceServer(s, p) }

const heads = "refs/heads/"

// WikiBranch is a wiki's one branch.
const WikiBranch = "main"

// InLine checks git exchanges against the security rules that run in the
// request (security-signals.md §4.2, §4.5): principal and repo are
// gitdb's ids. server.Server does.
//
// gitdb caches the role answers that let a caller in, so a rule that
// counts git.access can't count those. Instead, while one enforces for
// the caller's enterprise (GitCounting), the answer is marked
// (count_exchanges), and gitdb asks CountExchange, never from its cache,
// before each exchange it admits: an advertisement, an ls-refs, a clone,
// a fetch (each POST of an HTTPS negotiation) or a push, as git_access
// records them. So the counts are the detector's, and the exchange that
// crosses a limit is refused.
type InLine interface {
	GitCounting(ctx context.Context, principal, actingFor, repo int64) (bool, error)
	// GitExchange: refuse is why it's refused; an error, that the rules
	// couldn't be checked.
	GitExchange(ctx context.Context, rec server.GitAccessRecord) (refuse string, err error)
	// ForgetRules drops the rules read: they changed (NOTIFY
	// hagane_authz {"rules":true}).
	ForgetRules()
}

// SetInLine sets who checks git exchanges in-line; without one, none is.
func (p *Provider) SetInLine(i InLine) { p.inline.Store(&i) }

// Check decides one operation. Before a clone, fetch or push gitdb learns
// the caller's role, asking for admin, then write, then read, with no ref;
// the first of those it allows is marked for counting when the in-line
// rules count the caller's git exchanges (InLine), anonymous ones
// included, unless it's Hagane's own (it checked the request it came
// from). A push's refs are asked of
// with their ref, and aren't.
func (p *Provider) Check(ctx context.Context, req *authzv1.CheckRequest) (*authzv1.CheckResponse, error) {
	resp, err := p.check(ctx, req)
	il := p.inline.Load()
	if err != nil || il == nil || !resp.GetAllow() || req.GetRef() != "" || p.own(req.GetPrincipalId()) {
		return resp, err
	}
	switch req.GetOp() {
	case authzv1.Op_OP_READ, authzv1.Op_OP_WRITE, authzv1.Op_OP_ADMIN:
	default:
		return resp, err
	}
	count, err := (*il).GitCounting(ctx, req.GetPrincipalId(), req.GetActingForPrincipalId(), req.GetRepositoryId())
	if err != nil {
		slog.Error("authz: in-line rules", "err", err)
		return nil, status.Error(codes.Unavailable, "authorization is unavailable")
	}
	if !count {
		return resp, nil
	}
	// A gitdb that doesn't count exchanges would serve them uncounted.
	if !req.GetCountsExchanges() {
		slog.Error("authz: in-line rules count git, but this gitdb doesn't count exchanges (CheckRequest.counts_exchanges): upgrade gitdb")
		return nil, status.Error(codes.Unavailable, "authorization is unavailable")
	}
	resp = proto.CloneOf(resp)
	resp.CountExchanges = true
	return resp, nil
}

// own says whether gitdb principal who is Hagane's own account, which
// in-line rules don't count: Hagane checked the request it acts for. An
// anonymous caller (0) is counted, by address.
func (p *Provider) own(who int64) bool {
	forge := p.forge.Load()
	return forge != 0 && who == forge
}

// CountExchange counts one git exchange that a marked answer admits
// (InLine), and refuses it when it takes an in-line rule over its limit.
// It fails closed: Unavailable when the rules can't be checked.
func (p *Provider) CountExchange(ctx context.Context, req *authzv1.CountExchangeRequest) (*authzv1.CountExchangeResponse, error) {
	c, il := req.GetCheck(), p.inline.Load()
	if il == nil || p.own(c.GetPrincipalId()) {
		return &authzv1.CountExchangeResponse{Allow: true}, nil
	}
	why, err := (*il).GitExchange(ctx, server.GitAccessRecord{Repo: c.GetRepositoryId(), RepoPath: c.GetRepositoryPath(),
		Principal: c.GetPrincipalId(), ActingFor: c.GetActingForPrincipalId(), Credential: c.GetCredentialId(), AuthMethod: c.GetAuthMethod(),
		Transport: req.GetTransport(), Service: req.GetService(), Kind: req.GetKind(), Wants: req.GetWants(), Haves: req.GetHaves(),
		Shallow: req.GetShallow(), Filter: req.GetFilter(), Outcome: "ok", ClientIP: c.GetClientIp(), UserAgent: req.GetUserAgent(),
		GitProtocol: req.GetGitProtocol()})
	if err != nil {
		slog.Error("authz: in-line rules", "err", err)
		return nil, status.Error(codes.Unavailable, "authorization is unavailable")
	}
	if why != "" {
		return &authzv1.CountExchangeResponse{Reason: why}, nil
	}
	return &authzv1.CountExchangeResponse{Allow: true}, nil
}

func (p *Provider) check(ctx context.Context, req *authzv1.CheckRequest) (*authzv1.CheckResponse, error) {
	if p.opt.Refusing != nil && req.GetOp() != authzv1.Op_OP_READ {
		if why, refused := p.opt.Refusing(); refused {
			return p.deny(why), nil
		}
	}
	// A repo's wiki (00270) is decided as the repo is, but for its rules:
	// no ruleset or agent branch is the wiki's, and its branch is main.
	wiki := false
	if id := req.GetRepositoryId(); id != 0 && req.GetOp() != authzv1.Op_OP_IMPORT {
		parent, err := p.q.WikiParent(ctx, id)
		if err != nil {
			slog.Error("authz: a wiki", "err", err)
			return nil, status.Error(codes.Unavailable, "authorization is unavailable")
		}
		if parent != 0 {
			req = proto.CloneOf(req)
			req.RepositoryId, wiki = parent, true
		}
	}
	who := req.GetPrincipalId()
	if req.GetAuthMethod() == sshKey {
		k, err := p.sshKeyOf(ctx, req.GetCredentialId(), who, req.GetRepositoryId())
		if err != nil {
			slog.Error("authz: ssh key", "err", err)
			return nil, status.Error(codes.Unavailable, "authorization is unavailable")
		}
		switch {
		case k.Kind == "frozen":
			return p.deny("this SSH key is frozen: see your security page"), nil
		case k.Kind == "deploy" && req.GetActingForPrincipalId() == 0:
			resp, err := p.checkDeployKey(ctx, req, k)
			if err != nil {
				slog.Error("authz: deploy key", "err", err)
				return nil, status.Error(codes.Unavailable, "authorization is unavailable")
			}
			return resp, nil
		case k.Kind != "user":
			return p.deny("this SSH key isn't one Hagane knows"), nil
		}
	}
	if req.GetAuthMethod() == sshCert {
		if why, err := p.checkSSHCert(ctx, req); err != nil {
			slog.Error("authz: ssh certificate", "err", err)
			return nil, status.Error(codes.Unavailable, "authorization is unavailable")
		} else if why != "" {
			return p.deny(why), nil
		}
	}
	if req.GetOp() == authzv1.Op_OP_IMPORT {
		return p.checkImport(ctx, req)
	}
	// The caller's address, for IP allowlists (00117). Hagane acting for
	// someone has none of theirs: the request it came from was checked.
	ip := req.GetClientIp()
	viaHagane := false
	if who != 0 && who == p.forge.Load() {
		if req.GetActingForPrincipalId() == 0 {
			return p.allow(), nil
		}
		who, ip, viaHagane = req.GetActingForPrincipalId(), "", true
	}
	from, err := p.q.GitdbCheckFrom(ctx, db.GitdbCheckFromParams{Principal: who, Repo: req.GetRepositoryId(), Ip: clientIP(ip)})
	if err != nil {
		slog.Error("authz: check", "err", err)
		return nil, status.Error(codes.Unavailable, "authorization is unavailable")
	}
	// Agent tasks' branches (agent/<login>/...). Through Hagane's API,
	// Hagane has checked them. Over git, an agent (with a task's git
	// token, 00155) writes only under its own, and nobody else writes a
	// task's.
	if op, ok := p.ruleOp(req.GetOp()); ok && !viaHagane && !wiki && req.GetRef() != "" {
		why := ""
		if from.Kind == "agent" {
			login, err := p.q.GitdbAgentLogin(ctx, who)
			if err != nil {
				slog.Error("authz: an agent's login", "err", err)
				return nil, status.Error(codes.Unavailable, "authorization is unavailable")
			}
			if !rules.AgentOwnBranch(req.GetRef(), login) {
				why = "over git, an agent writes only under agent/" + login + "/"
			}
		} else if strings.HasPrefix(req.GetRef(), rules.AgentBranches) {
			task, err := p.q.GitdbIsAgentTaskBranch(ctx, db.GitdbIsAgentTaskBranchParams{Repo: req.GetRepositoryId(), Ref: req.GetRef()})
			if err != nil {
				slog.Error("authz: agent task branches", "err", err)
				return nil, status.Error(codes.Unavailable, "authorization is unavailable")
			}
			why = rules.AgentBranch(req.GetRef(), op, "", "", task)
		}
		if why != "" {
			return &authzv1.CheckResponse{Allow: false, Reason: why, Ttl: durationpb.New(p.opt.TTL)}, nil
		}
	}
	if from.Frozen {
		// security-signals.md §5.2: frozen, in the enterprise or the
		// repo's org, the principal does nothing over git.
		return &authzv1.CheckResponse{Allow: false, Reason: "your account is frozen here: see your security page",
			Ttl: durationpb.New(p.opt.TTL)}, nil
	}
	// A pull mirror (00271) takes refs only from its remote, which Hagane
	// fetches as itself (allowed above): nobody writes it, through
	// Hagane's API or over git.
	if op := req.GetOp(); op != authzv1.Op_OP_READ && !wiki && from.RepoFound {
		pull, err := p.q.GitdbPullMirror(ctx, req.GetRepositoryId())
		if err != nil {
			slog.Error("authz: a pull mirror", "err", err)
			return nil, status.Error(codes.Unavailable, "authorization is unavailable")
		}
		if pull {
			return &authzv1.CheckResponse{Allow: false, Reason: "this repository is a pull mirror: it takes changes only from its remote",
				Ttl: durationpb.New(p.opt.TTL)}, nil
		}
	}
	// An agent can't use git on a repo that hides files from agents
	// (docs/design/agent-hidden-files.md): a clone can't leave files out
	// and keep its commits' ids. gitdb learns a caller's role by asking
	// for admin, then write, each of which grants reading, so every op
	// is refused, a push's too. Hagane's own reads and writes for an agent
	// (viaHagane) filter what they return and are checked by the policy
	// hook, so they go on.
	if !viaHagane && from.RepoFound {
		hid, err := p.agentHidden(ctx, who, req.GetRepositoryId())
		if err != nil {
			slog.Error("authz: agent-hidden files", "err", err)
			return nil, status.Error(codes.Unavailable, "authorization is unavailable")
		}
		if hid != nil {
			return &authzv1.CheckResponse{Allow: false, Reason: AgentHiddenRefusal, Ttl: durationpb.New(p.opt.TTL)}, nil
		}
	}
	row := db.GitdbCheckRow{Known: from.Known, Kind: from.Kind, DefaultBranch: from.DefaultBranch, RepoFound: from.RepoFound, Perms: from.Perms}
	if wiki {
		row.DefaultBranch = WikiBranch
	}
	allow, reason := Decide(req.GetOp(), req.GetRef(), row)
	if !allow && from.IpRefused {
		reason = ipRefused(ip)
	}
	if allow && !wiki {
		allow, reason, err = p.rules(ctx, who, req, row)
		if err != nil {
			slog.Error("authz: rulesets", "err", err)
			return nil, status.Error(codes.Unavailable, "authorization is unavailable")
		}
	}
	if !allow {
		return &authzv1.CheckResponse{Allow: false, Reason: reason, Ttl: durationpb.New(p.opt.TTL)}, nil
	}
	return p.allow(), nil
}

// checkImport decides OP_IMPORT, which skips the secret scan and every ref
// rule: only Hagane's own account, for no one, on a repo being imported.
// gitdb never reuses the answer.
func (p *Provider) checkImport(ctx context.Context, req *authzv1.CheckRequest) (*authzv1.CheckResponse, error) {
	if who := req.GetPrincipalId(); who == 0 || who != p.forge.Load() || req.GetActingForPrincipalId() != 0 {
		return &authzv1.CheckResponse{Reason: "only Hagane imports"}, nil
	}
	importing, err := p.q.GitdbImporting(ctx, req.GetRepositoryId())
	if err != nil {
		slog.Error("authz: import", "err", err)
		return nil, status.Error(codes.Unavailable, "authorization is unavailable")
	}
	if !importing {
		return &authzv1.CheckResponse{Reason: "this repository isn't being imported"}, nil
	}
	return &authzv1.CheckResponse{Allow: true}, nil
}

// rules applies the repo's rulesets to a ref write gitdb asks about, as
// Hagane's API does to its own (internal/rules). A write with no ref (a
// push's admission) is decided ref by ref later. Evaluate-mode hits are
// audited: once per answer gitdb didn't have cached, so a push may log a
// hit at admission and again on the check right before it commits.
func (p *Provider) rules(ctx context.Context, who int64, req *authzv1.CheckRequest, row db.GitdbCheckRow) (bool, string, error) {
	op, ok := p.ruleOp(req.GetOp())
	if !ok || req.GetRef() == "" || who == 0 {
		return true, "", nil
	}
	return p.decideRules(ctx, who, req.GetRepositoryId(), req.GetRef(), op, row)
}

// ruleOp is the ruleset operation a ref op of gitdb's is, if any.
func (p *Provider) ruleOp(op authzv1.Op) (rules.Op, bool) {
	switch op {
	case authzv1.Op_OP_WRITE:
		// A create or an update: the policy hook, if gitdb runs it, tells
		// them apart; without it both rules refuse.
		if p.opt.PolicyHook {
			return rules.Touch, true
		}
		return rules.Write, true
	case authzv1.Op_OP_FORCE_PUSH:
		return rules.ForcePush, true
	case authzv1.Op_OP_DELETE_REF:
		return rules.Delete, true
	}
	return 0, false
}

// decideRules applies the repo's rulesets to op on ref by gitdb principal
// who, auditing evaluate-mode hits. It says whether op may go ahead and,
// if not, why.
func (p *Provider) decideRules(ctx context.Context, who, repoID int64, ref string, op rules.Op, row db.GitdbCheckRow) (bool, string, error) {
	sets, repo, err := p.rulesets(ctx, who, repoID, row)
	if err != nil || len(sets) == 0 {
		return err == nil, "", err
	}
	blocking, evaluated := rules.Check(sets, repo, ref, op, row.Kind == "agent")
	if err := p.auditEvaluated(ctx, who, repoID, op.String(), ref, evaluated); err != nil {
		return false, "", err
	}
	if len(blocking) > 0 {
		return false, blocking[0].Message(), nil
	}
	return true, "", nil
}

// auditEvaluated records evaluate-mode hits, as a request does.
func (p *Provider) auditEvaluated(ctx context.Context, who, repoID int64, op, ref string, hits []rules.Hit) error {
	for _, h := range hits {
		id, _ := uuid.Parse(h.RulesetID)
		if err := p.q.AuditRulesetEvaluated(ctx, db.AuditRulesetEvaluatedParams{Principal: who, Repo: repoID,
			RulesetID: id, Op: op, Ref: ref, Rule: h.Rule, At: time.Now().UTC()}); err != nil {
			return err
		}
	}
	return nil
}

// rulesets are the rulesets on a repo, as who sees them (bypass marked).
func (p *Provider) rulesets(ctx context.Context, who, repoID int64, row db.GitdbCheckRow) ([]rules.Ruleset, rules.Repo, error) {
	rows, err := p.q.GitdbRulesets(ctx, db.GitdbRulesetsParams{Principal: who, Repo: repoID})
	if err != nil || len(rows) == 0 {
		return nil, rules.Repo{}, err
	}
	sets := make([]rules.Ruleset, 0, len(rows))
	for _, r := range rows {
		rs := rules.Ruleset{ID: r.ID.String(), Name: r.Name, Level: r.Level, Target: r.Target, Enforcement: r.Enforcement,
			RefInclude: r.RefInclude, RefExclude: r.RefExclude, RepoInclude: r.RepoInclude, RepoExclude: r.RepoExclude,
			Bypassed: r.Bypassed}
		var ps rules.Params
		rs.Rules, ps = rules.ParseRules(r.Rules)
		rs.SetParams(ps)
		sets = append(sets, rs)
	}
	return sets, rules.Repo{Name: rows[0].RepoName, DefaultBranch: row.DefaultBranch}, nil
}

// AgentHiddenRefusal is what git tells an agent that may not use git on
// a repo.
const AgentHiddenRefusal = "this repository hides files from agents, so an agent can't clone, fetch or push it: use Hagane's API or MCP"

// agentHidden is what repo (gitdb's id) hides from gitdb principal who:
// nil unless who is an agent and the repo hides files.
func (p *Provider) agentHidden(ctx context.Context, who, repo int64) (*agenthide.Matcher, error) {
	if who == 0 {
		return nil, nil
	}
	row, err := p.q.GitdbAgentHidden(ctx, db.GitdbAgentHiddenParams{Principal: who, Repo: repo})
	if err != nil {
		return nil, err
	}
	return agenthide.New(row.OrgPatterns, row.RepoPatterns), nil
}

func (p *Provider) allow() *authzv1.CheckResponse {
	return &authzv1.CheckResponse{Allow: true, Ttl: durationpb.New(p.opt.TTL)}
}

// Decide maps an op onto Hagane's permissions:
//
//	READ        repo.contents.read
//	WRITE       repo.branches.write
//	FORCE_PUSH  repo.branches.delete, as rewriting a branch loses history as
//	            deleting it does; never the default branch
//	DELETE_REF  repo.branches.delete; never the default branch
//	ADMIN       repo.settings.write (gitdb asks it for SetHead)
//
// Agents may not force-push or delete over git: those need an approval,
// which only Hagane's API asks for.
func Decide(op authzv1.Op, ref string, row db.GitdbCheckRow) (bool, string) {
	switch {
	case !row.Known:
		return false, "not a Hagane account"
	case !row.RepoFound:
		return false, "not a Hagane repository"
	}
	var need string
	destructive := false
	switch op {
	case authzv1.Op_OP_READ:
		need = "repo.contents.read"
	case authzv1.Op_OP_WRITE:
		need = "repo.branches.write"
	case authzv1.Op_OP_FORCE_PUSH, authzv1.Op_OP_DELETE_REF:
		need, destructive = "repo.branches.delete", true
	case authzv1.Op_OP_ADMIN:
		need = "repo.settings.write"
	default:
		return false, "unknown operation"
	}
	// refs/pull/N/head mirrors a fork's pull request head: Hagane's own.
	if op != authzv1.Op_OP_READ && op != authzv1.Op_OP_ADMIN && strings.HasPrefix(ref, "refs/pull/") {
		return false, "refs/pull/ is Hagane's: push your branch, and the pull request follows"
	}
	if !slices.Contains(row.Perms, need) {
		if slices.Contains(row.Perms, "repo.contents.read") {
			return false, "you need " + need + " on this repository"
		}
		return false, "repository not found"
	}
	if destructive {
		if ref == heads+row.DefaultBranch {
			return false, "the default branch can't be rewritten or deleted"
		}
		if row.Kind == "agent" {
			return false, "agents rewrite and delete branches through Hagane's API, with an approval"
		}
	}
	return true, ""
}

// --- Watch ---

// watchBuffer is how far a watcher may fall behind before its stream is
// ended (gitdb then reconnects and drops its whole cache).
const watchBuffer = 256

// Watch streams invalidations until the client goes away or falls behind.
func (p *Provider) Watch(_ *authzv1.WatchRequest, stream grpc.ServerStreamingServer[authzv1.WatchResponse]) error {
	ch := make(chan *authzv1.Invalidation, watchBuffer)
	p.mu.Lock()
	p.watchers[ch] = struct{}{}
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		if _, ok := p.watchers[ch]; ok {
			delete(p.watchers, ch)
			close(ch)
		}
		p.mu.Unlock()
	}()
	for {
		select {
		case <-stream.Context().Done():
			return nil
		case inv, ok := <-ch:
			if !ok {
				return status.Error(codes.ResourceExhausted, "watcher fell behind")
			}
			if err := stream.Send(&authzv1.WatchResponse{Invalidation: inv}); err != nil {
				return err
			}
		}
	}
}

// LFS gives out tokens for a repo's Git LFS files, to someone who logged in
// over SSH: key, principal and repo are gitdb's ids. server.Server does.
type LFS interface {
	LFSLogin(ctx context.Context, key, principal, repo int64, write bool) (href string, header map[string]string, ttl time.Duration, err error)
}

// SetLFS sets who answers git-lfs-authenticate; without one, gitdb says
// there is no such command.
func (p *Provider) SetLFS(l LFS) { p.lfs.Store(&l) }

// LFSAuthenticate answers git-lfs-authenticate on gitdb's SSH door. It
// decides by Check, as a clone or a push would be.
func (p *Provider) LFSAuthenticate(ctx context.Context, req *authzv1.LFSAuthenticateRequest) (*authzv1.LFSAuthenticateResponse, error) {
	l, c := p.lfs.Load(), req.GetCheck()
	if l == nil {
		return nil, status.Error(codes.Unimplemented, "no Git LFS here")
	}
	op := c.GetOp()
	if c.GetPrincipalId() == 0 || c.GetActingForPrincipalId() != 0 || c.GetRef() != "" || op != authzv1.Op_OP_READ && op != authzv1.Op_OP_WRITE ||
		c.GetAuthMethod() != sshKey && c.GetAuthMethod() != sshCert {
		return nil, status.Error(codes.PermissionDenied, "not an SSH login")
	}
	d, err := p.Check(ctx, c)
	if err != nil {
		return nil, err
	}
	if !d.GetAllow() {
		return nil, status.Error(codes.PermissionDenied, d.GetReason())
	}
	key := int64(0)
	if c.GetAuthMethod() == sshKey {
		key = c.GetCredentialId()
	}
	href, header, ttl, err := (*l).LFSLogin(ctx, key, c.GetPrincipalId(), c.GetRepositoryId(), op == authzv1.Op_OP_WRITE)
	if errors.Is(err, server.ErrNoLFS) {
		return nil, status.Error(codes.Unimplemented, err.Error())
	}
	if err != nil {
		slog.Error("authz: lfs", "err", err)
		return nil, status.Error(codes.Unavailable, "Git LFS is unavailable")
	}
	return &authzv1.LFSAuthenticateResponse{Href: href, Header: header, ExpiresIn: durationpb.New(ttl)}, nil
}

// Invalidate sends inv to every watcher, ending the stream of any that is
// full rather than dropping the event.
func (p *Provider) Invalidate(inv *authzv1.Invalidation) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for ch := range p.watchers {
		select {
		case ch <- inv:
		default:
			delete(p.watchers, ch)
			close(ch)
		}
	}
}

// Watchers is how many gitdb routers are watching.
func (p *Provider) Watchers() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.watchers)
}

type notice struct {
	All        bool    `json:"all"`
	Principals []int64 `json:"principals"`
	Repos      []int64 `json:"repos"`
	// Rules: the security rules changed (server.forgetInLine), so the
	// in-line rules are read again before gitdb asks.
	Rules bool `json:"rules"`
}

// Listen relays NOTIFY hagane_authz to the watchers until ctx ends. After
// losing the connection it invalidates everything, since notices may have
// been missed, and listens again.
func (p *Provider) Listen(ctx context.Context) error {
	for first := true; ; first = false {
		err := p.listen(ctx, !first)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		slog.Warn("authz: lost the notification connection", "err", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func (p *Provider) listen(ctx context.Context, missed bool) error {
	pc, err := p.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	// The connection is in LISTEN mode for good: don't give it back.
	conn := pc.Hijack()
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, "LISTEN hagane_authz"); err != nil {
		return err
	}
	if missed {
		if il := p.inline.Load(); il != nil {
			(*il).ForgetRules()
		}
		p.Invalidate(&authzv1.Invalidation{All: true})
	}
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		var msg notice
		if err := json.NewDecoder(strings.NewReader(n.Payload)).Decode(&msg); err != nil {
			slog.Error("authz: bad notice", "payload", n.Payload, "err", err)
			msg = notice{All: true, Rules: true}
		}
		if il := p.inline.Load(); il != nil && msg.Rules {
			(*il).ForgetRules()
		}
		p.Invalidate(&authzv1.Invalidation{All: msg.All, PrincipalIds: msg.Principals, RepositoryIds: msg.Repos})
	}
}

// clientIP is gitdb's client_ip as Postgres takes it: "" when it's unknown,
// and 0.0.0.0, in no allowlist but 0.0.0.0/0, when it doesn't parse, so a
// garbled address fails closed.
func clientIP(ip string) string {
	if ip == "" {
		return ""
	}
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return "0.0.0.0"
	}
	return a.Unmap().String()
}

// ipRefused is why an address outside an org's IP allowlist is refused.
func ipRefused(ip string) string {
	return "your address (" + ip + ") isn't on this organization's IP allowlist"
}
