package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store/db"
)

// SSH certificate authorities an enterprise trusts (00179,
// docs/design/saml-and-ssh-certificates.md, slice 2). Each is registered
// in gitdb, site-wide: gitdb checks a certificate (its signature, window,
// options and principal) and names the CA in what it asks Hagane, which
// decides the rest (authz's checkSSHCert).

// ErrSSHCAExists: gitdb already trusts that key, not through Hagane.
var ErrSSHCAExists = errors.New("gitdb trusts that SSH CA already")

// gitSSHCAs registers SSH CAs in gitdb: the gitdb adapter does.
type gitSSHCAs interface {
	AddSSHCA(ctx context.Context, publicKey string) (int64, error)
	DisableSSHCA(ctx context.Context, id int64) error
}

func sshCAAPI(r db.SSHCAsRow) api.SSHCertificateAuthority {
	out := api.SSHCertificateAuthority{Id: r.ID, Name: r.Name, PublicKey: r.PublicKey, Fingerprint: r.Fingerprint,
		Orgs: r.Orgs, Registered: r.Registered, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt}
	if out.Orgs == nil {
		out.Orgs = []string{}
	}
	if r.Removed {
		out.RemovedAt = r.RemovedAt
	}
	return out
}

func (s *Server) sshCAs(ctx context.Context, eid uuid.UUID) ([]api.SSHCertificateAuthority, error) {
	rows, err := q(ctx).SSHCAs(ctx, eid)
	if err != nil {
		return nil, internalError(err)
	}
	out := make([]api.SSHCertificateAuthority, len(rows))
	for i, r := range rows {
		out[i] = sshCAAPI(r)
	}
	return out, nil
}

func (s *Server) ListEnterpriseSSHCertificateAuthorities(ctx context.Context, req api.ListEnterpriseSSHCertificateAuthoritiesRequestObject) (api.ListEnterpriseSSHCertificateAuthoritiesResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	items, err := s.sshCAs(ctx, eid)
	if err != nil {
		return nil, err
	}
	return api.ListEnterpriseSSHCertificateAuthorities200JSONResponse(api.SSHCertificateAuthorityList{Items: items}), nil
}

func (s *Server) AddEnterpriseSSHCertificateAuthority(ctx context.Context, req api.AddEnterpriseSSHCertificateAuthorityRequestObject) (api.AddEnterpriseSSHCertificateAuthorityResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	b := req.Body
	name := strings.TrimSpace(b.Name)
	if name == "" {
		return nil, invalid("name", "Give the CA a name.")
	}
	k, perr := parseSSHKey(b.Key)
	if perr != nil {
		return nil, perr
	}
	gk, ok := s.git.(gitSSHCAs)
	if !ok {
		return nil, problem(http.StatusServiceUnavailable, "not_configured", "This Hagane has no SSH.")
	}
	orgs := b.Orgs
	if orgs == nil {
		orgs = []string{}
	}
	r, err := q(ctx).SSHCAAdd(ctx, db.SSHCAAddParams{EnterpriseID: eid, Name: name, PublicKey: k.line, Fingerprint: k.fingerprint,
		Orgs: orgs, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	switch {
	case r.Problem == "forbidden":
		return nil, problem(http.StatusForbidden, "forbidden", "Only those who manage the enterprise's security trust CAs.")
	case r.Problem == "exists":
		return nil, problem(http.StatusConflict, "already_exists", "That CA's key is, or was, trusted already. A removed CA's key can't be trusted again: make a new CA.")
	case strings.HasPrefix(r.Problem, "no_org:"):
		return nil, invalid("orgs", "The enterprise has no org "+strings.TrimPrefix(r.Problem, "no_org:")+".")
	case r.Problem != "":
		return nil, internalError(errors.New("ssh ca: " + r.Problem))
	}
	// The row goes with this request's transaction if gitdb refuses.
	gid, err := gk.AddSSHCA(ctx, k.line)
	if errors.Is(err, ErrSSHCAExists) {
		return nil, problem(http.StatusConflict, "already_exists", "gitdb trusts that CA's key already, outside Hagane.")
	}
	if err != nil {
		return nil, err
	}
	if err := q(ctx).SSHCARegistered(ctx, db.SSHCARegisteredParams{ID: r.ID, GitdbID: gid}); err != nil {
		s.disableSSHCA(ctx, gk, gid)
		return nil, internalError(err)
	}
	all, err := s.sshCAs(ctx, eid)
	if err != nil {
		return nil, err
	}
	var out api.SSHCertificateAuthority
	for _, c := range all {
		if c.Id == r.ID {
			out = c
		}
	}
	st := stateFrom(ctx)
	st.resource = "ssh_ca:" + r.ID.String()
	st.detail = map[string]any{"name": name, "fingerprint": k.fingerprint, "orgs": out.Orgs}
	return api.AddEnterpriseSSHCertificateAuthority201JSONResponse(out), nil
}

// disableSSHCA undoes a registration this request made, when Hagane didn't
// keep the CA after all.
func (s *Server) disableSSHCA(ctx context.Context, gk gitSSHCAs, id int64) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := gk.DisableSSHCA(ctx, id); err != nil {
		slog.WarnContext(ctx, "ssh cas: disabling a CA Hagane didn't keep", "gitdb_id", id, "err", err)
	}
}

func (s *Server) RemoveEnterpriseSSHCertificateAuthority(ctx context.Context, req api.RemoveEnterpriseSSHCertificateAuthorityRequestObject) (api.RemoveEnterpriseSSHCertificateAuthorityResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	gid, err := q(ctx).SSHCARemove(ctx, db.SSHCARemoveParams{EnterpriseID: eid, ID: req.CaId, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if gid < 0 {
		return nil, notFound()
	}
	// Hagane stops trusting it now (authz's check reads ssh_cas); gitdb
	// stops taking its certificates too.
	if gid > 0 {
		gk, ok := s.git.(gitSSHCAs)
		if !ok {
			return nil, problem(http.StatusServiceUnavailable, "not_configured", "This Hagane has no SSH.")
		}
		if err := gk.DisableSSHCA(ctx, gid); err != nil {
			return nil, err
		}
	}
	st := stateFrom(ctx)
	st.resource = "ssh_ca:" + req.CaId.String()
	st.detail = map[string]any{"ssh_ca": req.CaId}
	return api.RemoveEnterpriseSSHCertificateAuthority204Response{}, nil
}
