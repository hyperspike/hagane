package testdb

import (
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/access"
)

// The graph's tests name repos by path, as Codeboard named scopes: each
// path below is one Hagane repo with a fixed id, in the org its first
// segment names. A path may end in #name, for a second repo beside the
// one at the path (a scope that held two repositories).
var fixtureRepos = []string{
	"acme", "acme/platform", "acme/platform/payments", "acme/platform/payments#web",
	"acme/platform/payments#ledger-api", "acme/platform/payments#on", "acme/platform/payments#off",
	"acme/platform/payments#late", "acme/platform/billing", "acme/data", "acme/data/warehouse",
	"globex", "globex/vault",
}

var fixtureNS = uuid.MustParse("7d6f3e0a-5c1b-4d2e-9f8a-0b1c2d3e4f50")

// RepoID is the fixed id of the repo at path.
func RepoID(path string) uuid.UUID { return uuid.NewSHA1(fixtureNS, []byte("repo:"+path)) }

// OrgID is the fixed id of the org path is in.
func OrgID(path string) uuid.UUID {
	org, _, _ := strings.Cut(path, "/")
	org, _, _ = strings.Cut(org, "#")
	return uuid.NewSHA1(fixtureNS, []byte("org:"+org))
}

// Repo is the repo at path, named as its last segment (or its #name).
func Repo(path string) access.Repo {
	name := path[strings.LastIndexAny(path, "/#")+1:]
	return access.Repo{ID: RepoID(path), OrgID: OrgID(path), Name: name}
}

// Role is a grant's strength.
type Role int

// Roles, weakest first.
const (
	Reader Role = iota + 1
	Writer
	Maintainer
)

// Caller is a new principal with no grants.
func Caller(name, kind string) access.Caller {
	return access.Caller{ID: uuid.New(), Kind: kind, DisplayName: name}
}

// Member is a new human principal with one grant.
func Member(name, path string, role Role, cascade bool) access.Caller {
	return Grant(Caller(name, "human"), path, role, cascade)
}

// Grant adds role on the repo at path to c, and on the repos below it when
// cascade is set, as Hagane would grant them. Any grant reads the repo's
// org; a maintainer of an org's root path administers the org.
func Grant(c access.Caller, path string, role Role, cascade bool) access.Caller {
	g := &c.Grants
	for _, r := range fixtureRepos {
		scope, _, _ := strings.Cut(r, "#")
		if scope != path && r != path && !(cascade && strings.HasPrefix(r, path+"/")) {
			continue
		}
		id := RepoID(r)
		switch role {
		case Reader:
			g.ReadRepos = append(g.ReadRepos, id)
		case Writer:
			g.WriteRepos = append(g.WriteRepos, id)
		case Maintainer:
			g.AdminRepos = append(g.AdminRepos, id)
		}
	}
	org := OrgID(path)
	g.ReadOrgs = append(g.ReadOrgs, org)
	if role == Maintainer && !strings.ContainsAny(path, "/#") {
		g.AdminOrgs = append(g.AdminOrgs, org)
	}
	return c
}
