// Package server is Hagane's API server: the generated strict handlers
// behind the spec-driven middleware, on the PostgreSQL store and gitdb.
//
// Each request runs in one PostgreSQL transaction (txMiddleware) that sets
// the caller for row-level security. Authorization, the change itself, and
// its audit record all happen in it, so a change is never committed without
// its record, and a check never sees a different state from the change.
package server

import (
	"context"
	"crypto/sha256"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/google/uuid"
	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/jackc/pgx/v5"
	middleware "github.com/oapi-codegen/nethttp-middleware"

	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/attest/attestkey"
	"github.com/hyperspike/hagane/internal/auditlake"
	"github.com/hyperspike/hagane/internal/auditlog"
	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/cache"
	"github.com/hyperspike/hagane/internal/detect"
	"github.com/hyperspike/hagane/internal/detect/counter"
	"github.com/hyperspike/hagane/internal/egress"
	"github.com/hyperspike/hagane/internal/geoip"
	"github.com/hyperspike/hagane/internal/i18n"
	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/jira"
	"github.com/hyperspike/hagane/internal/kms"
	"github.com/hyperspike/hagane/internal/licence"
	"github.com/hyperspike/hagane/internal/localpw"
	"github.com/hyperspike/hagane/internal/mail"
	"github.com/hyperspike/hagane/internal/maintenance"
	"github.com/hyperspike/hagane/internal/ratelimit"
	"github.com/hyperspike/hagane/internal/search"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/slack"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/spiffe"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/taint"
	"github.com/hyperspike/hagane/internal/wag"
	"github.com/hyperspike/hagane/internal/wake"
	"github.com/hyperspike/hagane/internal/window"
)

type (
	StrictHandlerFunc    = api.StrictHandlerFunc
	StrictMiddlewareFunc = api.StrictMiddlewareFunc
)

// Server holds the store and gitdb.
type Server struct {
	store *store.Store
	// ssfES384 makes the Shared Signals transmitter's ES384 key ready
	// (ssf.Transmitter.EnsureES384), so an owner choosing ES384 learns at
	// once if it can't be made; nil (tests), it isn't checked.
	ssfES384 func(context.Context) error
	// maint is the maintenance mode (maintenance.go); nil is always off.
	maint *maintenance.Watcher
	// leases is the last read-only window as scale sets' leases see it
	// (runner_scale_sets.go).
	leases leaseWindow
	// win keeps what the window must while the database can't be written
	// (window.go); nil without Valkey.
	win *window.Window
	// logs wakes the streams following job logs (streamJobLogs).
	logs   feed[int64]
	chat   feed[uuid.UUID] // NOTIFY hagane_chat's followers
	git    Git
	clock  func() time.Time
	skew   atomic.Int64 // Advance, for expiry tests
	issuer *issuer.Issuer
	gitURL string
	// sshURL is gitdb's SSH door, as ssh://git@host[:port].
	sshURL string
	// planWake wakes a planning worker (RunGraphBuilds); planningFrom,
	// a test's, replaces what enters a planning file.
	planWake     chan struct{}
	planningFrom func(ctx context.Context, repo uuid.UUID, branch string) (*GraphPlanning, error)
	// baseURL is Hagane's own URL, to know references written as one.
	baseURL string
	// passkeyRP is the WebAuthn relying party, from baseURL (passkeys.go).
	passkeyRP passkeyRP
	// argon2 and breach are local accounts' passwords'
	// (localcredentials.go).
	argon2              localpw.Params
	breach              localpw.Breach
	blobs               blobstore.Store
	attachmentQuota     int64
	chatAttachmentQuota int64
	releaseQuota        int64
	pkg                 pkgOptions
	pkgProxy            pkgProxy
	lfsQuota            int64
	lfsMaxObject        int64
	lfsDirect           bool        // clients may reach the blob store
	lfsUploads          atomic.Bool // and it checks what they send
	mail                mail.Sender
	spiffe              *spiffe.Verifier
	wag                 *wag.Verifier
	seal                secrets.Sealer
	keys                *kms.Keyring   // enterprises' own keys; nil without
	auditKeys           *auditlog.Keys // opens audit records' people; nil without a secret store
	graph               Graph
	// policies caches policy files read, by policy repo and commit, in
	// this process: a parsed ruleset isn't stored elsewhere.
	policies *lru.Cache[string, policyState]
	auth     *authCache // credentials and repo metadata (C8)
	// listens caches the events a commit's workflows run on.
	listens *cache.Local[map[string]bool]
	// search answers forge-wide searches; Postgres's indexes when nil.
	search search.Backend
	// issueSem finds issues by meaning; none when nil.
	issueSem IssueSemantic
	imports  ImportOptions
	slack    slack.App
	jira     jira.Client
	// mailLocale is the language mail is written in (D14): i18n.Default
	// until there are others to choose from.
	mailLocale string
	jiraTok    jiraTokens
	registry   *registry
	attest     *attestkey.Keyring
	// hosted is Hagane's own bucket for hosted audit tables, which the
	// Iceberg REST catalog serves; nil for none. lakeHosted is its
	// settings.
	hosted     *auditlake.Hosted
	lakeHosted auditlake.HostedOptions
	lic        licenceCache
	// orgStorageQuota is the instance's default org storage limit
	// (HAGANE_ORG_STORAGE_QUOTA), 0 for none; health is the health page's.
	orgStorageQuota int64
	health          healthState

	// limiter is the rate limits (RateLimit); nil for none.
	limiter *ratelimit.Limiter
	// results is the read-through cache of results that can be computed
	// again; nil for none (docs/design/caching.md).
	results *cache.Results
	// wake wakes the pollers when the database says there's work.
	wake         *wake.Hub
	rateSettings rateSettings
	// sigStore is the signals database, and signals its writer; nil for
	// none, when nothing is recorded (security-signals.md §2).
	sigStore *signals.Store
	signals  *signals.Writer
	// geo resolves signals' addresses (nil: none); sigSettings caches each
	// enterprise's signal settings; hourly is onceAnHour without Valkey,
	// minutely the 429s' gate.
	geo         *geoip.Resolver
	sigSettings sigSettings
	sigOrgs     sigOrgs
	hourly      gate
	minutely    gate
	// taint is agents' runs' state, for the trust boundary; boundaries
	// its rules' settings.
	taint      *taint.Store
	boundaries boundaryRules
	// inline is the in-line rules (inline_rules.go), counter where they
	// count: Valkey's, or this process's without it.
	inline  inlineRules
	counter detect.Counter
	// vulnExtra are the security overview's sources besides its own
	// (AddVulnSource).
	vulnExtra []VulnSource
}

// Options configure a Server.
type Options struct {
	// Now is the clock; time.Now by default.
	Now func() time.Time
	// AuditLakeHosted is Hagane's own bucket for hosted audit tables
	// (HAGANE_AUDIT_LAKE_HOSTED); nil for none.
	AuditLakeHosted *auditlake.Hosted
	// Slack is this server's Slack app (D12), if its operator registered one.
	Slack slack.App
	// Jira reaches Atlassian's API (D12); https://api.atlassian.com by default.
	Jira jira.Client
	// Issuer signs git tokens; without one, createGitToken is 503.
	Issuer *issuer.Issuer
	// SPIFFE verifies bots' JWT-SVIDs; without one, none is accepted.
	SPIFFE *spiffe.Verifier
	// WAG verifies outside agents' workload authorization grants; without
	// one, POST /oauth/token is 503.
	WAG *wag.Verifier
	// Secrets seals the secrets the API is given (client secrets, stream
	// secrets); without one, setting any is 503. With Keys, Keys seals,
	// with this as its instance store.
	Secrets secrets.Sealer
	// Keys keeps enterprises' own keys (docs/design/customer-kms.md): it
	// seals in their scope, and their requests are refused while their key
	// is unavailable. Without it, enterprises can't set one.
	Keys *kms.Keyring
	// GitURL is where Hagane serves git over HTTPS (its base URL, when it
	// proxies git to gitdb): repositories' clone_url is under it. Empty
	// gives none.
	GitURL string
	// GitSSHURL is gitdb's SSH address, as ssh://git@host[:port]:
	// repositories' ssh_url is under it. Empty gives none.
	GitSSHURL string
	// BaseURL is Hagane's external URL: a link to an issue under it is a
	// reference to the issue. Empty knows none.
	BaseURL string
	// Blobs keeps attachments and Actions artifacts; without it, there are
	// none, and downloading one is 503.
	Blobs blobstore.Store
	// AttachmentQuota is the bytes a repo's attachments may take;
	// DefaultAttachmentQuota by default.
	AttachmentQuota int64
	// ChatAttachmentQuota is the bytes an org's channels' attachments may
	// take; DefaultChatAttachmentQuota by default.
	ChatAttachmentQuota int64
	// ReleaseQuota is the bytes a repo's release files may take;
	// DefaultReleaseQuota by default.
	ReleaseQuota int64
	// LFSQuota is the bytes of Git LFS files uploaded to a repo, and
	// LFSMaxObject one file's; DefaultLFSQuota and DefaultLFSMaxObject by
	// default.
	LFSQuota, LFSMaxObject int64
	// LFSDirect sends git-lfs to the blob store itself, when that's S3:
	// for downloads, and for uploads once CheckLFSUploads has passed.
	LFSDirect bool
	// Mail sends the notifications people want mailed; without it, none are.
	Mail mail.Sender
	// Graph reads code graphs; without it, no branch has one.
	Graph Graph
	// IssueSemantic finds issues by meaning, for searchIssues and
	// listSimilarIssues; without it, issues are found by their words.
	IssueSemantic IssueSemantic
	// IssueIndex answers issue searches in place of Postgres, which still
	// answers any it can't (internal/searchidx).
	IssueIndex search.IssueIndex
	// Import is how other forges are reached to import from.
	Import ImportOptions
	// Registry is the OCI registry; without its Storage, there's none.
	Registry RegistryOptions
	// PackageQuota is the bytes a repo's packages may take, images and
	// the others together (docs/design/packages.md §1); the registry's
	// Quota, or DefaultPackageQuota, by default.
	PackageQuota int64
	// PackageProxy is the dependency proxy's npm, PyPI and Maven upstreams
	// (package_proxy.go), where reads of packages that aren't here fall
	// through to.
	PackageProxy PackageProxyOptions
	// MavenSnapshotBuilds is how many builds of a Maven SNAPSHOT are kept;
	// DefaultMavenSnapshotBuilds when it's 0.
	MavenSnapshotBuilds int
	// Attest signs attestations (docs/design/attestations.md); without
	// it, pushes get none and createAttestation is 503.
	Attest *attestkey.Keyring
	// Limiter is the rate limits RateLimit applies; without one, none.
	Limiter *ratelimit.Limiter
	// State is Valkey's state every process shares (HAGANE_VALKEY_URL):
	// in-line rules count there, and in this process without it.
	State *cache.Cache
	// Results is the read-through cache; without it, everything is
	// computed each time.
	Results *cache.Results
	// Wake, when set, wakes the pollers on NOTIFY hagane_wake; serve runs
	// its listener (wake.Hub.Listen).
	Wake *wake.Hub
	// Signals is the security signals database; without it, no signals are
	// recorded. RunSignals runs its workers.
	Signals *signals.Store
	// Geo resolves signals' addresses to networks and places; nil for none.
	Geo *geoip.Resolver
	// Licence is how the cell's licence is checked (docs/design/shipping.md, §3).
	Licence LicenceOptions
	// Maintenance is the cell's maintenance mode; nil is always off.
	Maintenance *maintenance.Watcher
	// Window keeps sessions, revocations and their audit records while
	// the database can't be written (window.go); nil without Valkey.
	Window *window.Window
	// OrgStorageQuota is the instance's default limit on what an org
	// stores (HAGANE_ORG_STORAGE_QUOTA), under its enterprise's and its
	// own; 0 is none (docs/design/org-quotas-and-health.md).
	OrgStorageQuota int64
	// Health is what the health page probes (getEnterpriseHealth).
	Health HealthOptions
	// Argon2 hashes local accounts' passwords; localpw.Default when zero.
	Argon2 localpw.Params
	// Breach checks local accounts' new passwords: the bundled list, and
	// a Pwned Passwords range API when its URL is set
	// (HAGANE_PWNED_PASSWORDS_URL).
	Breach localpw.Breach
}

// NewServer returns a server on a store (connected as hagane_app) and gitdb.
func NewServer(st *store.Store, git Git, opts Options) *Server {
	s := &Server{store: st, git: git, clock: opts.Now, issuer: opts.Issuer, spiffe: opts.SPIFFE, wag: opts.WAG, seal: opts.Secrets, keys: opts.Keys, gitURL: strings.TrimSuffix(opts.GitURL, "/"),
		sshURL:  strings.TrimSuffix(opts.GitSSHURL, "/"),
		baseURL: strings.TrimSuffix(opts.BaseURL, "/"), blobs: opts.Blobs, mail: opts.Mail, graph: opts.Graph, issueSem: opts.IssueSemantic, imports: opts.Import, slack: opts.Slack, jira: opts.Jira, mailLocale: i18n.Default,
		planWake: make(chan struct{}, graphPlanningWorkers), argon2: opts.Argon2, breach: opts.Breach}
	if s.attachmentQuota = opts.AttachmentQuota; s.attachmentQuota <= 0 {
		s.attachmentQuota = DefaultAttachmentQuota
	}
	if s.chatAttachmentQuota = opts.ChatAttachmentQuota; s.chatAttachmentQuota <= 0 {
		s.chatAttachmentQuota = DefaultChatAttachmentQuota
	}
	if s.releaseQuota = opts.ReleaseQuota; s.releaseQuota <= 0 {
		s.releaseQuota = DefaultReleaseQuota
	}
	if s.lfsQuota = opts.LFSQuota; s.lfsQuota <= 0 {
		s.lfsQuota = DefaultLFSQuota
	}
	if s.lfsMaxObject = opts.LFSMaxObject; s.lfsMaxObject <= 0 {
		s.lfsMaxObject = DefaultLFSMaxObject
	}
	s.lfsDirect = opts.LFSDirect
	s.limiter = opts.Limiter
	if opts.State != nil {
		s.counter = counter.NewValkey(opts.State.Client)
	} else {
		s.counter = counter.NewMemory()
	}
	s.taint = taint.New(s.store.Queries(), s.now)
	s.results = opts.Results
	s.wake = opts.Wake
	s.listens = cache.NewLocal(opts.Results, listensKind, maxListens)
	s.policies, _ = lru.New[string, policyState](maxPolicies)
	s.auth = newAuthCache()
	s.geo = opts.Geo
	s.lic.opt = opts.Licence
	if s.lic.opt.Keys == nil {
		s.lic.opt.Keys = licence.Keys
	}
	s.maint = opts.Maintenance
	s.orgStorageQuota = max(opts.OrgStorageQuota, 0)
	s.health.opt = opts.Health
	s.win = opts.Window
	s.hourly.window, s.minutely.window = time.Hour, time.Minute
	if opts.Signals != nil {
		s.sigStore, s.signals = opts.Signals, signals.NewWriter(opts.Signals, 10000)
	}
	if opts.Registry.Storage != nil {
		s.registry = newRegistry(s, opts.Registry)
	}
	s.pkg = pkgOptions{quota: opts.PackageQuota, snapshotBuilds: opts.MavenSnapshotBuilds}
	s.pkgProxy = newPkgProxy(opts.PackageProxy, s.registry)
	if s.pkg.quota <= 0 {
		s.pkg.quota = opts.Registry.Quota
	}
	if s.pkg.quota <= 0 {
		s.pkg.quota = DefaultPackageQuota
	}
	if s.registry != nil {
		s.registry.Quota = s.pkg.quota // one quota for a repo's packages
	}
	s.attest = opts.Attest
	if s.hosted = opts.AuditLakeHosted; s.hosted != nil {
		s.lakeHosted = s.hosted.Options()
	}
	if s.clock == nil {
		s.clock = time.Now
	}
	if s.imports.HTTP == nil {
		s.imports.HTTP = egress.Client(false, 30*time.Second)
	}
	if opts.IssueIndex != nil {
		s.search = indexSearch{ix: opts.IssueIndex}
	}
	if s.keys != nil {
		s.seal = s.keys // it seals with Secrets outside enterprises' keys
	}
	if s.seal == nil {
		s.seal = secrets.None{}
	}
	if w := auditlog.SealerWrapper(s.seal); auditlog.CanSeal(w) {
		s.auditKeys = auditlog.NewKeys(w)
	}
	return s
}

// New builds the handler: the same generated handlers mounted at /api/v1
// (bearer tokens) and /api/ui (session cookie plus cross-origin protection).
func New(s *Server) http.Handler {
	mux := http.NewServeMux()
	for _, m := range []struct{ prefix, surface string }{{"/api/v1", "public"}, {"/api/ui", "ui"}} {
		strict := api.NewStrictHandlerWithOptions(s,
			// Run order is the reverse of this list: the span's name, surface, a large upload's bytes, tx, refusals, authorize,
			// agentPolicy, audit, renderBodies, hidePaths (agent-hidden files).
			[]StrictMiddlewareFunc{s.hidePaths, s.renderBodies, s.audit, s.agentPolicy, s.authorize, s.refusals, s.txMiddleware, s.spoolUploads, surface(m.surface), traceOperation},
			api.StrictHTTPServerOptions{RequestErrorHandlerFunc: requestError, ResponseErrorHandlerFunc: responseError})
		h := api.HandlerWithOptions(strict, api.StdHTTPServerOptions{
			BaseURL:          m.prefix,
			ErrorHandlerFunc: requestError,
		})
		// A release file is too large to read into memory for the
		// validator: spoolUploads takes its body, and has its own limit.
		whole, bodyless := validator(m.prefix, false)(h), validator(m.prefix, true)(h)
		h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isUpload(r) {
				bodyless.ServeHTTP(w, r)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, maxRequest)
			whole.ServeHTTP(w, r)
		})
		if m.surface == "ui" {
			h = s.sessionAuth(h)
			cop := http.NewCrossOriginProtection()
			cop.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writeProblem(w, r, problem(http.StatusForbidden, "cross_origin", "Cross-origin request refused."))
			}))
			h = cop.Handler(h)
		} else {
			h = s.bearerAuth(h)
		}
		mux.Handle(m.prefix+"/", h)
	}
	// The SPA's sync hub (chat now, live documents later): a websocket,
	// outside the spec, signed in by the session cookie.
	mux.Handle("GET /api/ui/sync", s.sessionAuth(http.HandlerFunc(s.ServeSync)))
	return mux
}

// validatorSpec is the spec the validators check against, decoded once
// per process: decoding it is about half a gigabyte of allocation, New
// makes two validators for each mount, and the tests make a server for
// each test. The validators only read it.
var validatorSpec = sync.OnceValues(func() (*openapi3.T, error) {
	spec, err := api.GetSwagger()
	if err != nil {
		return nil, err
	}
	spec.Servers = nil // matched by Prefix instead
	return spec, nil
})

// validators holds one validator per prefix and bodyless, built once per
// process. Each one's router compiles a regexp for every path in the spec,
// about 20 MB, and New makes four. The tests make a server for each test,
// and before this kept every server's routers alive: 11 GB by the end of
// internal/server's tests. A validator holds no server's state, so one can
// serve them all.
var validators sync.Map // validatorKey → func(http.Handler) http.Handler

type validatorKey struct {
	prefix   string
	bodyless bool
}

// validator checks requests against the spec (patterns, lengths, enums,
// required fields), which the strict server's binding does not. With
// bodyless it leaves the body unread, and unchecked.
func validator(prefix string, bodyless bool) func(http.Handler) http.Handler {
	k := validatorKey{prefix, bodyless}
	if v, ok := validators.Load(k); ok {
		return v.(func(http.Handler) http.Handler)
	}
	v, _ := validators.LoadOrStore(k, newValidator(prefix, bodyless))
	return v.(func(http.Handler) http.Handler)
}

func newValidator(prefix string, bodyless bool) func(http.Handler) http.Handler {
	spec, err := validatorSpec()
	if err != nil {
		panic(err)
	}
	return middleware.OapiRequestValidatorWithOptions(spec, &middleware.Options{
		Prefix: prefix,
		Options: openapi3filter.Options{
			AuthenticationFunc: openapi3filter.NoopAuthenticationFunc, // authn is ours
			MultiError:         true,
			ExcludeRequestBody: bodyless,
		},
		ErrorHandlerWithOpts: func(ctx context.Context, err error, w http.ResponseWriter, r *http.Request, _ middleware.ErrorHandlerOpts) {
			validationError(w, r, err)
		},
	})
}

// authenticate looks a secret up. A missing, revoked or expired credential
// is nil, as is any store error (logged as a 401 to the caller, not a 500,
// so a probe learns nothing). So is a frozen one: only the API's own
// authentication (lookup) tells its caller why (403 frozen), and lets a
// frozen person's session reach their security page.
func (s *Server) authenticate(ctx context.Context, secret string) (*Principal, *Credential, error) {
	p, c, err := s.lookup(ctx, secret)
	if p != nil && p.Frozen != "" {
		return nil, nil, err
	}
	return p, c, err
}

// dormantAfter is how long unused a credential's next use is dormant
// (the dormant-credential rule, security-signals.md §4.3).
const dormantAfter = 30 * 24 * time.Hour

// lookup is authenticate, frozen credentials and principals included.
func (s *Server) lookup(ctx context.Context, secret string) (*Principal, *Credential, error) {
	// RateLimit has looked this secret up already.
	if a, ok := ctx.Value(authKey).(*authResult); ok && a.secret == secret {
		return a.p, a.c, nil
	}
	hash := hashSecret(secret)
	row, err := s.authenticateRow(ctx, hash, s.now())
	if store.NotFound(err) && s.spiffe != nil && spiffe.LooksLikeJWT(secret) {
		// A JWT-SVID: verified once, then a credential like any other
		// until it expires.
		id, verr := s.spiffe.Verify(ctx, secret)
		if verr != nil {
			slog.Debug("spiffe: refused an SVID", "err", verr)
			return nil, nil, nil
		}
		// Registering one writes: during read-only, an SVID not yet seen
		// waits until the cell writes again.
		if !s.writable() {
			return nil, nil, s.refuseInMaintenance()
		}
		if _, err := s.store.Queries().RegisterSVIDIn(ctx, db.RegisterSVIDInParams{EnterpriseID: id.Enterprise, SpiffeID: id.ID,
			TrustDomain: id.TrustDomain, Kid: id.Kid,
			SecretHash: hashSecret(secret), ExpiresAt: id.Expires, At: s.now()}); err != nil {
			return nil, nil, err
		}
		row, err = s.authenticateRow(ctx, hash, s.now())
	}
	if store.NotFound(err) {
		if s.windowOpen() {
			return s.windowLookup(ctx, hash)
		}
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if s.windowOpen() && s.denied(ctx, row.CredentialID) {
		return nil, nil, nil
	}
	p := &Principal{ID: row.PrincipalID.String(), Login: row.Login, Kind: row.Kind, Enterprise: row.EnterpriseID.String(),
		GitdbUser: row.GitdbUser, Frozen: row.Frozen, FrozenReason: row.FrozenReason}
	if row.Kind == "agent" {
		p.OnBehalfOf, p.OnBehalfLogin = row.OnBehalfOf.String(), row.OnBehalfLogin
	}
	c := &Credential{ID: row.CredentialID.String(), Kind: row.CredentialKind, Principal: p.ID, Perms: row.Permissions,
		AuthenticatedAt: row.AuthenticatedAt, Provider: row.ProviderSlug, StepUpPending: row.StepUpPending,
		StepUpMaxAge: time.Duration(row.StepUpMaxAge) * time.Second,
		Job:          strings.HasPrefix(secret, actions.JobTokenPrefix),
		DBSC: dbscBinding{Enabled: row.DbscEnabled, Bound: row.DbscBound, Cookie: row.DbscCookieHash,
			Expires: row.DbscCookieExpires, Prev: row.DbscPrevHash, PrevExpires: row.DbscPrevExpires}}
	// Use keeps a session from going idle and tells admins a token is
	// live; the function writes at most once a minute.
	// Not while read-only: a session may then go idle sooner by as long
	// as the window lasts.
	if now := s.now(); now.Sub(row.LastUsedAt) > time.Minute && s.writable() {
		if !row.LastUsedAt.Equal(time.Unix(0, 0)) && now.Sub(row.LastUsedAt) >= dormantAfter {
			c.DormantDays = int(now.Sub(row.LastUsedAt) / (24 * time.Hour))
		}
		if err := s.store.Queries().TouchCredential(ctx, db.TouchCredentialParams{ID: row.CredentialID, At: now}); err != nil {
			return nil, nil, err
		}
		s.auth.touched(hash, now)
	}
	for _, id := range row.RepoIds {
		c.Repos = append(c.Repos, id.String())
	}
	return p, c, nil
}

func (s *Server) bearerAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := r.Header.Get("Authorization"); h != "" {
			tok, ok := strings.CutPrefix(h, "Bearer ")
			var p *Principal
			var c *Credential
			var err error
			if ok {
				p, c, err = s.lookup(r.Context(), tok)
			}
			if err != nil {
				writeProblem(w, r, lookupProblem(err))
				return
			}
			// A session cookie's secret is not a bearer token.
			if p == nil || !bearerKind(c.Kind) {
				pr := problem(http.StatusUnauthorized, "unauthenticated", "Invalid token.")
				if rp := s.refusedUnauthenticated(r, tok, pr); rp != nil {
					pr = rp // token probing, in-line
				}
				writeProblem(w, r, pr)
				return
			}
			s.sight(r, p, c)
			ctx := context.WithValue(r.Context(), principalKey, p)
			r = r.WithContext(context.WithValue(ctx, credentialKey, c))
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) sessionAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ck, err := r.Cookie("__Host-session"); err == nil {
			p, c, err := s.lookup(r.Context(), ck.Value)
			if err != nil {
				writeProblem(w, r, lookupProblem(err))
				return
			}
			// Sessions are for humans: an agent credential is never a session,
			// so x-agent approval (202) can't happen on /api/ui.
			if p != nil && c.Kind == "session" && p.Kind != "agent" {
				if !s.dbscBound(w, r, ck.Value, c) {
					return
				}
				s.sight(r, p, c)
				// An admin's session that impersonates runs as the person.
				ip, ic, err := s.impersonating(r.Context(), p, c)
				if err != nil {
					writeProblem(w, r, lookupProblem(err))
					return
				}
				if ip != nil {
					p, c = ip, ic
				}
				ctx := context.WithValue(r.Context(), principalKey, p)
				r = r.WithContext(context.WithValue(ctx, credentialKey, c))
			}
		}
		next.ServeHTTP(w, r)
	})
}

// lookupProblem is how a failed lookup answers: its own problem (503 in
// maintenance), or a 500.
func lookupProblem(err error) *Problem {
	var p *Problem
	if errors.As(err, &p) {
		return p
	}
	return internalError(err)
}

// reqTx is the request's transaction.
type reqTx struct {
	tx pgx.Tx
	q  *db.Queries
	// caller is who the tx runs as, for work that outlives it (a stream).
	caller store.Caller
	// after runs once the transaction commits: what mustn't happen for a
	// change that rolls back (afterCommit).
	after *[]func()
}

// afterCommit runs f once the request's transaction has committed; never
// if it rolls back.
func afterCommit(ctx context.Context, f func()) {
	if t, _ := ctx.Value(txKey).(*reqTx); t != nil && t.after != nil {
		*t.after = append(*t.after, f)
	}
}

func txFrom(ctx context.Context) *reqTx {
	t, _ := ctx.Value(txKey).(*reqTx)
	if t == nil {
		panic("server: no request transaction")
	}
	return t
}

// q is the request transaction's queries.
func q(ctx context.Context) *db.Queries { return txFrom(ctx).q }

// savepoint runs f in a savepoint of the request's transaction: when f
// fails, what it wrote and the events it queued are undone, and the
// transaction goes on. It's for a step whose git writes can't be undone
// with the request's, so that its failure doesn't undo the records of the
// steps before it.
func savepoint(ctx context.Context, f func(ctx context.Context) error) error {
	tx, err := txFrom(ctx).tx.Begin(ctx)
	if err != nil {
		return internalError(err)
	}
	st := stateFrom(ctx)
	events := len(st.events)
	if err := f(context.WithValue(ctx, txKey, &reqTx{tx: tx, q: db.New(tx), after: txFrom(ctx).after})); err != nil {
		st.events = st.events[:events]
		if rerr := tx.Rollback(context.WithoutCancel(ctx)); rerr != nil {
			return internalError(errors.Join(err, rerr))
		}
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return internalError(err)
	}
	return nil
}

// txMiddleware runs the rest of the request in one transaction, read-only
// for GET and HEAD, except a GET with an x-audit event, which can write its
// audit record. It commits when the handler succeeds, and when an agent is
// told to get an approval (the pending Approval and its audit record must
// persist); everything else rolls back.
func (s *Server) txMiddleware(f StrictHandlerFunc, operationID string) StrictHandlerFunc {
	audited := specmeta.ByHandler[operationID].AuditEvent != ""
	exempt := specmeta.ByHandler[operationID].Maintenance
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, req any) (any, error) {
		var c store.Caller
		if p := principalFrom(ctx); p != nil {
			c.PrincipalID = p.ID
		}
		if cr := credentialFrom(ctx); cr != nil {
			c.CredentialID, c.SessionProvider = cr.dbIDs()
		}
		c.ClientIP = clientIP(r)
		readOnly := (r.Method == http.MethodGet || r.Method == http.MethodHead) && !audited
		// Every write is audited (specgen sees to it), so in maintenance
		// none starts.
		if !readOnly && s.throughWindow(exempt) {
			// Revoking mustn't wait: it reads here and writes to the
			// window (window.go).
			readOnly = true
			ctx = context.WithValue(ctx, windowKey, true)
		} else if !readOnly && exempt == "lease" && s.maintenanceState().LeaseFrozen() {
			// A heartbeat while nothing can be written: it reads, and the
			// lease holds through the window (runner_scale_sets.go).
			readOnly = true
			ctx = context.WithValue(ctx, leaseFrozenKey, true)
		} else if !readOnly {
			if p := s.refuseInMaintenance(exempt); p != nil {
				return nil, p
			}
		}
		tx, qs, err := s.store.Tx(ctx, c, readOnly)
		if err != nil {
			return nil, internalError(err)
		}
		// The tx outlives nothing: a streamed body (RawBlob) reads from gitdb.
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		var after []func()
		resp, err := f(context.WithValue(ctx, txKey, &reqTx{tx: tx, q: qs, caller: c, after: &after}), w, r, req)
		var pending *approvalPending
		if err == nil || errors.As(err, &pending) {
			if cerr := tx.Commit(ctx); cerr != nil {
				if p := s.dbRefused(cerr); p != nil {
					return nil, p
				}
				return nil, internalError(cerr)
			}
			// What the write changed may be kept here (a revoked token, a
			// renamed repo), and its notice comes a moment later: the
			// response mustn't be followed by a use of the old answer
			// here. (Writes outside a request transaction, and other
			// replicas, rely on the notice.)
			if !readOnly {
				s.auth.reset()
			}
			for _, a := range after {
				a()
			}
		}
		return resp, err
	}
}

// Advance moves the clock forward, for expiry tests.
func (s *Server) Advance(d time.Duration) { s.skew.Add(int64(d)) }

// Clock is the time by the server's clock, for tests.
func (s *Server) Clock() time.Time { return s.now() }

func (s *Server) now() time.Time {
	return s.clock().Add(time.Duration(s.skew.Load())).UTC().Truncate(time.Microsecond)
}

func hashSecret(secret string) []byte {
	h := sha256.Sum256([]byte(secret))
	return h[:]
}

// clientIP is r's address for the request transaction's hagane.client_ip
// (00117). One that doesn't parse (a unix socket with no trusted proxy) is
// one no allowlist holds but 0.0.0.0/0: it fails closed.
func clientIP(r *http.Request) string {
	if ip, err := netip.ParseAddr(sourceIP(r)); err == nil {
		return ip.Unmap().String()
	}
	return "0.0.0.0"
}
