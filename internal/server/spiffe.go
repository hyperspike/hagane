package server

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/spiffe"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// SPIFFE trust domains (00021). The enterprise's owners choose which
// domains it trusts; its bots bound to a SPIFFE ID in one may then
// authenticate with a JWT-SVID (Server.authenticate).

func trustDomainAPI(r db.ListTrustDomainsRow) api.TrustDomain {
	out := api.TrustDomain{Name: r.Name, RefreshError: r.RefreshError, CreatedAt: r.CreatedAt, Keys: []api.TrustDomainKey{},
		UnbindablePrefixes: r.UnbindablePrefixes}
	if out.UnbindablePrefixes == nil {
		out.UnbindablePrefixes = []string{}
	}
	if r.BundleEndpoint != nil {
		out.BundleEndpoint = *r.BundleEndpoint
	}
	if r.RefreshedAt != nil {
		out.RefreshedAt = *r.RefreshedAt
	}
	var set jose.JSONWebKeySet
	_ = json.Unmarshal(r.Jwks, &set)
	for _, k := range set.Keys {
		out.Keys = append(out.Keys, api.TrustDomainKey{Kid: k.KeyID, Kty: ktyOf(k), Alg: k.Algorithm})
	}
	return out
}

func ktyOf(k jose.JSONWebKey) string {
	b, _ := k.MarshalJSON()
	var m struct {
		Kty string `json:"kty"`
	}
	_ = json.Unmarshal(b, &m)
	return m.Kty
}

func trustDomain(ctx context.Context, eid uuid.UUID, name string) (api.TrustDomain, error) {
	rows, err := q(ctx).ListTrustDomains(ctx, db.ListTrustDomainsParams{EnterpriseID: eid, Name: name})
	if err != nil {
		return api.TrustDomain{}, internalError(err)
	}
	if len(rows) == 0 {
		return api.TrustDomain{}, problem(http.StatusNotFound, "not_found", "The enterprise doesn't trust that trust domain.")
	}
	return trustDomainAPI(rows[0]), nil
}

func bundleProblem(field string, err error) *Problem {
	return &Problem{Status: 400, Code: "invalid_request", Title: "Bad Request", Detail: err.Error(),
		Errors: []FieldError{{Field: field, Message: err.Error()}}}
}

// bundle is the trust domain's keys: those given, or those its endpoint
// serves now (so a domain is never trusted with no keys).
func (s *Server) bundle(ctx context.Context, endpoint string, given *api.JWKS) (spiffe.Bundle, error) {
	if given != nil {
		raw, _ := json.Marshal(given)
		b, err := spiffe.ParseBundle(raw)
		if err != nil {
			return spiffe.Bundle{}, bundleProblem("bundle", err)
		}
		return b, nil
	}
	if s.spiffe == nil {
		return spiffe.Bundle{}, problem(http.StatusServiceUnavailable, "not_configured", "Hagane doesn't accept SPIFFE SVIDs here.")
	}
	fctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	b, err := spiffe.Fetch(fctx, s.spiffe.HTTP(), endpoint)
	if err != nil {
		return spiffe.Bundle{}, bundleProblem("bundle_endpoint", err)
	}
	return b, nil
}

func hintSeconds(b spiffe.Bundle) *int32 {
	if b.RefreshHint <= 0 {
		return nil
	}
	// The hint is the bundle endpoint's to set, so one past int32 seconds
	// (68 years) is held to that.
	secs := max(b.RefreshHint, time.Minute) / time.Second
	if secs > math.MaxInt32 {
		secs = math.MaxInt32
	}
	h := int32(secs)
	return &h
}

func (s *Server) ListTrustDomains(ctx context.Context, req api.ListTrustDomainsRequestObject) (api.ListTrustDomainsResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).ListTrustDomains(ctx, db.ListTrustDomainsParams{EnterpriseID: eid})
	if err != nil {
		return nil, internalError(err)
	}
	page := api.TrustDomainPage{Items: []api.TrustDomain{}}
	for _, r := range rows {
		page.Items = append(page.Items, trustDomainAPI(r))
	}
	return api.ListTrustDomains200JSONResponse(page), nil
}

func (s *Server) GetTrustDomain(ctx context.Context, req api.GetTrustDomainRequestObject) (api.GetTrustDomainResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	out, err := trustDomain(ctx, eid, req.TrustDomain)
	if err != nil {
		return nil, err
	}
	return api.GetTrustDomain200JSONResponse(out), nil
}

func (s *Server) CreateTrustDomain(ctx context.Context, req api.CreateTrustDomainRequestObject) (api.CreateTrustDomainResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	body := req.Body
	var given *api.JWKS
	if body.Bundle.Keys != nil {
		given = &body.Bundle
	}
	if (given == nil) == (body.BundleEndpoint == "") {
		return nil, bundleProblem("bundle", errOneOf)
	}
	b, err := s.bundle(ctx, body.BundleEndpoint, given)
	if err != nil {
		return nil, err
	}
	prefixes, err := unbindable(body.Name, body.UnbindablePrefixes)
	if err != nil {
		return nil, err
	}
	arg := db.CreateTrustDomainParams{EnterpriseID: eid, Name: body.Name, Jwks: b.JSON(), RefreshHintSeconds: hintSeconds(b), At: s.now(),
		UnbindablePrefixes: prefixes}
	if body.BundleEndpoint != "" {
		arg.BundleEndpoint, arg.RefreshedAt = &body.BundleEndpoint, &arg.At
	}
	if _, err := q(ctx).CreateTrustDomain(ctx, arg); err != nil {
		if store.IsUniqueViolation(err, "spiffe_trust_domains_name") {
			return nil, problem(http.StatusConflict, "already_trusted", "The enterprise already trusts that trust domain.")
		}
		if p := prefixesBound(err); p != nil {
			return nil, p
		}
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "trust_domain:" + body.Name
	st.detail = map[string]any{"name": body.Name, "bundle_endpoint": body.BundleEndpoint, "keys": keyIDs(b),
		"unbindable_prefixes": prefixes}
	out, err := trustDomain(ctx, eid, body.Name)
	if err != nil {
		return nil, err
	}
	return api.CreateTrustDomain201JSONResponse(out), nil
}

var errOneOf = errors.New("give one of bundle and bundle_endpoint")

// unbindable checks a trust domain's unbindable prefixes: each a path of
// the domain's own, and none twice.
func unbindable(td string, prefixes []string) ([]string, error) {
	out := []string{}
	seen := map[string]bool{}
	for _, p := range prefixes {
		rest, ok := strings.CutPrefix(p, "spiffe://"+td+"/")
		if !ok || rest == "" || strings.ContainsAny(rest, "?#") {
			return nil, &Problem{Status: 400, Code: "invalid_request", Title: "Bad Request",
				Detail: "An unbindable prefix must be a path in the trust domain.",
				Errors: []FieldError{{Field: "unbindable_prefixes", Message: "must start spiffe://" + td + "/"}}}
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out, nil
}

// prefixesBound is a 409 for prefixes a bot is already bound under.
func prefixesBound(err error) *Problem {
	if store.IsConstraint(err, "spiffe_trust_domains_prefixes_bound") {
		return problem(http.StatusConflict, "spiffe_id_bound",
			"A bot is bound to a SPIFFE ID under one of those prefixes. Unbind it first.")
	}
	return nil
}

func keyIDs(b spiffe.Bundle) []string {
	ids := []string{}
	for _, k := range b.Keys.Keys {
		ids = append(ids, k.KeyID)
	}
	return ids
}

func (s *Server) UpdateTrustDomain(ctx context.Context, req api.UpdateTrustDomainRequestObject) (api.UpdateTrustDomainResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	if _, err := trustDomain(ctx, eid, req.TrustDomain); err != nil {
		return nil, err
	}
	body := req.Body
	arg := db.UpdateTrustDomainParams{EnterpriseID: eid, Name: req.TrustDomain, At: s.now()}
	detail := map[string]any{"name": req.TrustDomain}
	if body.BundleEndpoint != nil {
		arg.SetEndpoint = true
		detail["bundle_endpoint"] = *body.BundleEndpoint
		if *body.BundleEndpoint != "" {
			arg.BundleEndpoint = body.BundleEndpoint
		}
	}
	if body.UnbindablePrefixes != nil {
		prefixes, err := unbindable(req.TrustDomain, *body.UnbindablePrefixes)
		if err != nil {
			return nil, err
		}
		arg.UnbindablePrefixes = prefixes
		detail["unbindable_prefixes"] = prefixes
	}
	if body.Bundle != nil || arg.BundleEndpoint != nil {
		endpoint := ""
		if arg.BundleEndpoint != nil {
			endpoint = *arg.BundleEndpoint
		}
		b, err := s.bundle(ctx, endpoint, body.Bundle)
		if err != nil {
			return nil, err
		}
		arg.Jwks, arg.RefreshHintSeconds = b.JSON(), hintSeconds(b)
		if body.Bundle == nil {
			arg.RefreshedAt = &arg.At
		}
		detail["keys"] = keyIDs(b)
	}
	if _, err := q(ctx).UpdateTrustDomain(ctx, arg); err != nil {
		if p := prefixesBound(err); p != nil {
			return nil, p
		}
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "trust_domain:"+req.TrustDomain, detail
	out, err := trustDomain(ctx, eid, req.TrustDomain)
	if err != nil {
		return nil, err
	}
	return api.UpdateTrustDomain200JSONResponse(out), nil
}

func (s *Server) DeleteTrustDomain(ctx context.Context, req api.DeleteTrustDomainRequestObject) (api.DeleteTrustDomainResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	n, err := q(ctx).DeleteTrustDomain(ctx, db.DeleteTrustDomainParams{EnterpriseID: eid, Name: req.TrustDomain})
	if err != nil {
		return nil, internalError(err)
	}
	if n == 0 {
		return nil, problem(http.StatusNotFound, "not_found", "The enterprise doesn't trust that trust domain.")
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "trust_domain:"+req.TrustDomain, map[string]any{"name": req.TrustDomain}
	return api.DeleteTrustDomain204Response{}, nil
}

// checkSPIFFE says a bot's SPIFFE ID is well formed and in a trust domain
// the org's enterprise trusts.
func checkSPIFFE(ctx context.Context, oid uuid.UUID, id string) error {
	td, err := spiffe.TrustDomain(id)
	if err != nil {
		return spiffeProblem()
	}
	ok, err := q(ctx).OrgTrustsDomain(ctx, db.OrgTrustsDomainParams{OrgID: oid, TrustDomain: td})
	if err != nil {
		return internalError(err)
	}
	if !ok {
		return untrustedDomain(td)
	}
	return nil
}

func untrustedDomain(td string) *Problem {
	return &Problem{Status: 400, Code: "untrusted_trust_domain", Title: "Bad Request",
		Detail: "The enterprise doesn't trust the trust domain " + td + ".",
		Errors: []FieldError{{Field: "spiffe_id", Message: "not in a trusted trust domain"}}}
}
