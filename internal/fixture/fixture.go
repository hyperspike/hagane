// Package fixture is the development and test data set: two enterprises,
// one org, five principals and three repos. Seed writes it as the schema
// owner, so it is for tests and `hagane serve -fixture`, never production.
//
// alice owns acme, the org and the enterprise; bob writes to widgets; carol is in another enterprise;
// dave is an acme member with no repo role; agent-bob is an agent acting for
// bob, granted admin on widgets but capped by bob's write.
package fixture

import (
	"context"
	"crypto/sha256"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Enterprise, org and repo ids.
const (
	EnterpriseAcme  = "11111111-1111-4111-8111-111111111111"
	EnterpriseOther = "22222222-2222-4222-8222-222222222222"
	RepoWidgets     = "33333333-3333-4333-8333-333333333333" // acme/widgets, private
	RepoSite        = "44444444-4444-4444-8444-444444444444" // acme/site, public
	RepoHandbook    = "55555555-5555-4555-8555-555555555555" // acme/handbook, internal
	OrgAcme         = "66666666-6666-4666-8666-666666666666"
)

// Principal ids.
const (
	Alice    = "a11ce000-0000-4000-8000-000000000001"
	Bob      = "b0b00000-0000-4000-8000-000000000002"
	Carol    = "ca201000-0000-4000-8000-000000000003"
	Dave     = "da7e0000-0000-4000-8000-000000000004"
	AgentBob = "a9e47b0b-0000-4000-8000-000000000005"
)

// Bearer tokens and session cookies.
const (
	TokenAlice    = "tok-alice"
	TokenBob      = "tok-bob"
	TokenCarol    = "tok-carol"
	TokenDave     = "tok-dave"
	TokenAgentBob = "tok-agent-bob"

	// An OAuth app bob authorized with repo:read only.
	TokenBobReadOnly = "tok-bob-read"
	// A fine-grained token: write, but only on widgets.
	TokenAliceWidgetsOnly = "tok-alice-widgets"

	SessionAlice = "sess-alice"
	SessionBob   = "sess-bob"
)

// Now is the fixture's clock at seeding.
var Now = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

// Branches are the fixture repos' branches beyond main, which the fake
// gitdb creates.
var Branches = map[string][]string{
	RepoWidgets: {"feature/x", "dev", "release-1", "release-2"},
	RepoSite:    {"feature/x"},
}

// Hash is how a credential's secret is stored.
func Hash(secret string) []byte {
	h := sha256.Sum256([]byte(secret))
	return h[:]
}

// Seed writes the fixture. pool must connect as the schema owner (or a
// superuser), with the built-in roles already synced. scopes resolves an
// OAuth scope to its permissions (specmeta.Scopes).
func Seed(ctx context.Context, pool *pgxpool.Pool, scopes map[string][]string) error {
	perms := func(names ...string) []string {
		var out []string
		for _, n := range names {
			out = append(out, scopes[n]...)
		}
		return out
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		b := &pgx.Batch{}
		b.Queue(`INSERT INTO enterprises (id, slug, name) VALUES ($1, 'acme', 'Acme'), ($2, 'other', 'Other')`,
			EnterpriseAcme, EnterpriseOther)
		b.Queue(`INSERT INTO principals (id, enterprise_id, login, kind, on_behalf_of) VALUES
			($1, $6, 'alice', 'user', NULL), ($2, $6, 'bob', 'user', NULL), ($3, $7, 'carol', 'user', NULL),
			($4, $6, 'dave', 'user', NULL), ($5, $6, 'agent-bob', 'agent', $2)`,
			Alice, Bob, Carol, Dave, AgentBob, EnterpriseAcme, EnterpriseOther)
		b.Queue(`INSERT INTO orgs (id, enterprise_id, login, name, gitdb_org) VALUES ($1, $2, 'acme', 'Acme', 'acme')`, OrgAcme, EnterpriseAcme)
		// The agent is a member of the org it belongs to, with no role of its
		// own beyond member.
		b.Queue(`INSERT INTO org_members (org_id, principal_id, role_id)
			SELECT $1, p.id, r.id FROM (VALUES ($2::uuid, 'owner'), ($3::uuid, 'member'), ($4::uuid, 'member'), ($5::uuid, 'member')) AS p(id, role)
			JOIN roles r ON r.enterprise_id IS NULL AND r.level = 'org' AND r.name = p.role`,
			OrgAcme, Alice, Bob, Dave, AgentBob)
		b.Queue(`INSERT INTO enterprise_members (enterprise_id, principal_id, role_id)
			SELECT $1, $2, r.id FROM roles r WHERE r.enterprise_id IS NULL AND r.level = 'enterprise' AND r.name = 'owner'`,
			EnterpriseAcme, Alice)
		b.Queue(`INSERT INTO repos (id, enterprise_id, org_id, name, visibility, default_branch, object_format, created_at, updated_at)
			VALUES ($1, $4, $5, 'widgets', 'private', 'main', 'sha1', $6, $6),
			       ($2, $4, $5, 'site', 'public', 'main', 'sha1', $6, $6),
			       ($3, $4, $5, 'handbook', 'internal', 'main', 'sha1', $6, $6)`,
			RepoWidgets, RepoSite, RepoHandbook, EnterpriseAcme, OrgAcme, Now)
		b.Queue(`INSERT INTO repo_grants (repo_id, principal_id, role_id)
			SELECT $1, p.id, r.id FROM (VALUES ($2::uuid, 'write'), ($3::uuid, 'admin')) AS p(id, role)
			JOIN roles r ON r.enterprise_id IS NULL AND r.level = 'repo' AND r.name = p.role`,
			RepoWidgets, Bob, AgentBob)
		// Every bot or agent token expires (internal/server/workloads.go), so
		// agent-bob's does too: far ahead, so a dev database's stays usable.
		for _, c := range []struct {
			secret, principal, kind string
			perms                   []string
			repos                   []string
			expires                 bool
		}{
			{TokenAlice, Alice, "token", nil, nil, false},
			{TokenBob, Bob, "token", nil, nil, false},
			{TokenCarol, Carol, "token", nil, nil, false},
			{TokenDave, Dave, "token", nil, nil, false},
			{TokenAgentBob, AgentBob, "token", nil, nil, true},
			{SessionAlice, Alice, "session", nil, nil, false},
			{SessionBob, Bob, "session", nil, nil, false},
			{TokenBobReadOnly, Bob, "token", perms("repo:read"), nil, false},
			{TokenAliceWidgetsOnly, Alice, "token", perms("repo:write", "approvals"), []string{RepoWidgets}, false},
		} {
			b.Queue(`INSERT INTO credentials (principal_id, kind, secret_hash, permissions, repo_ids, expires_at)
				VALUES ($1, $2, $3, $4, $5, CASE WHEN $6 THEN now() + interval '10 years' END)`,
				c.principal, c.kind, Hash(c.secret), c.perms, c.repos, c.expires)
		}
		return tx.SendBatch(ctx, b).Close()
	})
}
