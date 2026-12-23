package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Git LFS for SSH clones (00119, docs/design/lfs.md §8). git-lfs runs
// git-lfs-authenticate over SSH; gitdb, which has checked the key, asks
// Hagane's AuthzProvider, and it asks here for a token. The token is good
// for LFS alone, on one repo, to fetch or to push, for a quarter of an
// hour, and only while the key it was given for is there.

const (
	// lfsAudience keeps these tokens from being used as git's, and git's
	// or a job's OIDC tokens as these.
	lfsAudience = "hagane-lfs"
	lfsTTL      = 15 * time.Minute
	// lfsDeployKey is the subject of a deploy key's token.
	lfsDeployKey = "deploy-key"
)

// ErrNoLFS means Hagane can't give out LFS tokens: it has no signing key,
// or doesn't know its own address.
var ErrNoLFS = errors.New("no LFS tokens here")

// lfsGrant is what a token is for: gitdb's ids of the SSH key (0 for a
// certificate), the principal it logs in as, and the repo.
type lfsGrant struct {
	Key       int64 `json:"key"`
	Principal int64 `json:"principal"`
	Repo      int64 `json:"repo"`
	Write     bool  `json:"write"`
}

// LFSLogin is the repo's LFS address and the headers to send there, for
// someone gitdb let in by SSH and the AuthzProvider allowed to read the
// repo, or to push when write.
func (s *Server) LFSLogin(ctx context.Context, key, principal, repo int64, write bool) (string, map[string]string, time.Duration, error) {
	base := s.gitURL
	if base == "" {
		base = s.baseURL
	}
	if s.issuer == nil || base == "" {
		return "", nil, 0, ErrNoLFS
	}
	row, err := s.store.Queries().LFSSSH(ctx, db.LFSSSHParams{Principal: principal, Repo: repo})
	if err != nil {
		return "", nil, 0, err
	}
	sub := lfsDeployKey
	if row.PrincipalID != uuid.Nil {
		sub = row.PrincipalID.String()
	} else if key == 0 {
		return "", nil, 0, errors.New("lfs: an SSH login that is no one's")
	}
	tok, _, err := s.issuer.Sign(ctx, issuer.Token{Subject: sub, Audience: lfsAudience, TTL: lfsTTL,
		Claims: map[string]any{"lfs": lfsGrant{Key: key, Principal: principal, Repo: repo, Write: write}}})
	if err != nil {
		return "", nil, 0, err
	}
	return base + "/" + row.Owner + "/" + row.Name + ".git/info/lfs", map[string]string{"Authorization": "Bearer " + tok}, lfsTTL, nil
}

// lfsSSHCaller is the caller of a token LFSLogin gave out; ok is false for
// any other token.
func (s *Server) lfsSSHCaller(ctx context.Context, secret string) (c lfsCaller, ok bool, err error) {
	var extra struct {
		Grant *lfsGrant `json:"lfs"`
	}
	claims, err := s.issuer.Verify(ctx, secret, lfsAudience, &extra)
	if err != nil || extra.Grant == nil {
		return c, false, nil
	}
	g := extra.Grant
	c = lfsCaller{key: g.Key, token: secret, expires: claims.Expiry.Time(), gid: g.Principal, scope: &gitScope{Repos: []int64{g.Repo}, MaxRole: "read"}}
	if g.Write {
		c.scope.MaxRole = "write"
	}
	if claims.Subject == lfsDeployKey {
		c.deploy = true
		return c, true, nil
	}
	id, err := uuid.Parse(claims.Subject)
	if err != nil {
		return c, false, nil
	}
	p, gid, err := s.gitPrincipal(ctx, id)
	if err != nil {
		return c, true, err
	}
	c.p, c.gid = p, gid
	return c, true, nil
}

// checkSSHKey refuses a token whose key has been removed since.
func (c lfsCaller) checkSSHKey(ctx context.Context, qs *db.Queries, repo int64) error {
	if c.key == 0 {
		return nil
	}
	k, err := qs.GitdbSSHKey(ctx, db.GitdbSSHKeyParams{Credential: c.key, Principal: c.gid, Repo: repo})
	if err != nil {
		return err
	}
	if k.Kind != "user" {
		return lfsFail(http.StatusUnauthorized, "The SSH key was removed.")
	}
	return nil
}

// deployRepo is lfsTx's authorization for a deploy key: its repo, and
// what it may do there. qs is on a transaction with no principal.
func (c lfsCaller) deployRepo(ctx context.Context, qs *db.Queries, owner, name, ip string) (*repoRow, []string, error) {
	if err := qs.LFSDeployKey(ctx, c.key); err != nil {
		return nil, nil, err
	}
	row, err := qs.LFSDeployRepo(ctx, db.LFSDeployRepoParams{Owner: owner, Name: name})
	if store.NotFound(err) || err == nil && !slices.Contains(c.scope.Repos, row.GitdbID) {
		return nil, nil, lfsFail(http.StatusNotFound, "No such repository.")
	}
	if err != nil {
		return nil, nil, err
	}
	if ok, err := qs.GitdbIPAllows(ctx, db.GitdbIPAllowsParams{Repo: row.GitdbID, Ip: ip}); err != nil {
		return nil, nil, err
	} else if !ok {
		return nil, nil, lfsRefusedIP
	}
	return &repoRow{ID: row.ID.String(), Enterprise: row.EnterpriseID.String(), OrgID: row.OrgID.String(), Owner: row.Owner, Name: row.Name,
		GitdbID: row.GitdbID, Archived: row.Archived}, row.Perms, nil
}

// recordUpload audits an upload: a deploy key's by a function of its own,
// as it is no principal.
func (s *Server) recordUpload(ctx context.Context, c lfsCaller, repo *repoRow, oid string, size int64) error {
	detail := map[string]any{"oid": oid, "size": size}
	if !c.deploy {
		return s.record(ctx, AuditRecord{Event: "lfs.object.uploaded", Operation: "lfsUpload", Resource: "repo:" + repo.ID, Detail: detail}, "")
	}
	b, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	st := stateFrom(ctx)
	return q(ctx).LFSAuditDeploy(ctx, db.LFSAuditDeployParams{Repo: uuid.MustParse(repo.ID), Ip: st.sourceIP, Ua: st.userAgent, Detail: b, Now: s.now()})
}
