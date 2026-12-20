package server

import (
	"time"

	"hyperspike.io/sdlc/spikes/spectoolchain/internal/specmeta"
)

// Fixture IDs.
const (
	EnterpriseAcme  = "11111111-1111-4111-8111-111111111111"
	EnterpriseOther = "22222222-2222-4222-8222-222222222222"
	RepoWidgets     = "33333333-3333-4333-8333-333333333333" // acme/widgets, private
	RepoSite        = "44444444-4444-4444-8444-444444444444" // acme/site, public
	RepoHandbook    = "55555555-5555-4555-8555-555555555555" // acme/handbook, internal
)

// Tokens: alice owns acme; bob writes to widgets; carol is in another
// enterprise; dave is an acme member with no repo role; agent-bob is an
// agent acting for bob with write on widgets.
const (
	TokenAlice    = "tok-alice"
	TokenBob      = "tok-bob"
	TokenCarol    = "tok-carol"
	TokenDave     = "tok-dave"
	TokenAgentBob = "tok-agent-bob"

	TokenBobReadOnly      = "tok-bob-read"
	TokenAliceWidgetsOnly = "tok-alice-widgets"
)

func scopePerms(scopes ...string) []string {
	var out []string
	for _, sc := range scopes {
		out = append(out, specmeta.Scopes[sc]...)
	}
	return out
}

// NewFixture returns a server with two enterprises, one org and three repos.
func NewFixture() *Server {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	repo := func(id, name, vis string, branches ...string) *repoRow {
		r := &repoRow{ID: id, Enterprise: EnterpriseAcme, Owner: "acme", Name: name, Visibility: vis,
			DefaultBranch: "main", ObjectFormat: "sha256", Version: 1, Created: now, Updated: now,
			Branches: map[string]string{}, DeletedBranches: map[string]branchTomb{}}
		for _, b := range append([]string{"main"}, branches...) {
			r.Branches[b] = randomCommit()
		}
		return r
	}
	s := &Server{
		repos: map[string]*repoRow{
			RepoWidgets:  repo(RepoWidgets, "widgets", "private", "feature/x", "dev", "release-1", "release-2"),
			RepoSite:     repo(RepoSite, "site", "public"),
			RepoHandbook: repo(RepoHandbook, "handbook", "internal"),
		},
		orgs: map[string]string{"acme": EnterpriseAcme},
		principals: map[string]*Principal{
			"alice":     {ID: "alice", Kind: "user", Enterprise: EnterpriseAcme},
			"bob":       {ID: "bob", Kind: "user", Enterprise: EnterpriseAcme},
			"carol":     {ID: "carol", Kind: "user", Enterprise: EnterpriseOther},
			"dave":      {ID: "dave", Kind: "user", Enterprise: EnterpriseAcme},
			"agent-bob": {ID: "agent-bob", Kind: "agent", Enterprise: EnterpriseAcme, OnBehalfOf: "bob"},
		},
		tokens: map[string]*Credential{
			TokenAlice: {Principal: "alice"}, TokenBob: {Principal: "bob"}, TokenCarol: {Principal: "carol"},
			TokenDave: {Principal: "dave"}, TokenAgentBob: {Principal: "agent-bob"},
			"sess-alice": {Principal: "alice"}, "sess-bob": {Principal: "bob"},
			// An OAuth app bob authorized with repo:read only.
			TokenBobReadOnly: {Principal: "bob", Perms: scopePerms("repo:read")},
			// A fine-grained token: write, but only on widgets.
			TokenAliceWidgetsOnly: {Principal: "alice", Perms: scopePerms("repo:write", "approvals"), Repos: []string{RepoWidgets}},
		},
		approvals: map[string]*approvalRow{},
		grants: map[string]string{
			"org:acme:alice":                     "org/owner",
			"org:acme:bob":                       "org/member",
			"org:acme:dave":                      "org/member",
			"repo:" + RepoWidgets + ":bob":       "repo/write",
			"repo:" + RepoWidgets + ":agent-bob": "repo/admin", // capped by bob's own write
		},
		idem: map[string]string{},
		now:  func() time.Time { return now },
	}
	s.Git = newFakeGit(now, RepoWidgets, RepoSite)
	s.git = s.Git
	return s
}
