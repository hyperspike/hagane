package server

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/login/samlmeta"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Identity providers and single sign-on for the enterprise's owners
// (00029). Writes go through hagane_* functions that check
// enterprise.idps.write. Client secrets are write-only: sealed in the
// secret store (00031), bound to their row, and never read back.

var entraTenant = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

const (
	defaultSessionTTL  = 12 * 3600
	defaultIdleTimeout = 2 * 3600
)

func idpAPI(r db.EnterpriseIdpsRow) api.EnterpriseIdentityProvider {
	out := api.EnterpriseIdentityProvider{Slug: r.Slug, Kind: api.IdpKind(r.Kind), Issuer: r.Issuer, TenantId: r.TenantID,
		ClientId: r.ClientID, SubjectClaim: r.SubjectClaim, Scopes: orEmpty(r.Scopes), DisplayName: r.DisplayName,
		AutoProvision: r.AutoProvision, SessionTtl: int(r.SessionTtl), IdleTimeout: int(r.IdleTimeout),
		RequiredAcr: orEmpty(r.RequiredAcr), HasClientSecret: r.HasClientSecret, Disabled: r.Disabled,
		SignInPath: "/login/" + r.Slug, CallbackPath: "/login/" + r.Slug + "/callback"}
	if r.Kind == "saml" {
		_, out.CallbackPath = samlmeta.SPPaths(r.Slug)
	}
	return out
}

// withSAML adds a SAML provider's service provider and metadata to out.
func (s *Server) withSAML(ctx context.Context, eid uuid.UUID, out *api.EnterpriseIdentityProvider, md map[string]string) error {
	if out.Kind != api.IdpKindSaml {
		return nil
	}
	if md == nil {
		rows, err := q(ctx).EnterpriseIdpsSAML(ctx, eid)
		if err != nil {
			return internalError(err)
		}
		md = map[string]string{}
		for _, r := range rows {
			md[r.Slug] = r.Metadata
		}
	}
	entity, acs := samlmeta.SPPaths(out.Slug)
	out.Saml = api.IdpSAML{SpEntityId: s.baseURL + entity, SpMetadataUrl: s.baseURL + entity, AcsUrl: s.baseURL + acs,
		SpSloUrl: s.baseURL + samlmeta.SLOPath(out.Slug), Certificates: []api.IdpSAMLCertificate{}, SpCertificates: []api.IdpSAMLSPCertificate{}}
	opts, err := q(ctx).IdpSAMLOptions(ctx, db.IdpSAMLOptionsParams{EnterpriseID: eid, Slug: out.Slug})
	if err != nil && !store.NotFound(err) {
		return internalError(err)
	}
	out.Saml.AllowIdpInitiated, out.Saml.RequireEncryptedAssertions = opts.SamlAllowIdpInitiated, opts.SamlRequireEncrypted
	keys, err := q(ctx).IdpSAMLKeys(ctx, db.IdpSAMLKeysParams{EnterpriseID: eid, Slug: out.Slug, At: s.now()})
	if err != nil {
		return internalError(err)
	}
	for _, k := range keys {
		c, err := x509.ParseCertificate(k.Certificate)
		if err != nil {
			return internalError(err)
		}
		d := samlmeta.Describe(c)
		sc := api.IdpSAMLSPCertificate{Subject: d.Subject, NotAfter: d.NotAfter, Sha256: d.SHA256, CreatedAt: k.CreatedAt,
			Pem: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: k.Certificate}))}
		if k.Retired {
			t := k.RetiredAt.Add(samlmeta.KeyOverlap)
			sc.RetiresAt = t
		}
		out.Saml.SpCertificates = append(out.Saml.SpCertificates, sc)
	}
	if m, err := samlmeta.Parse([]byte(md[out.Slug])); err == nil {
		out.Saml.SsoUrl, out.Saml.SloUrl = m.SSOURL, m.SLOURL
		for _, c := range m.Certs {
			d := samlmeta.Describe(c)
			out.Saml.Certificates = append(out.Saml.Certificates, api.IdpSAMLCertificate{Subject: d.Subject, NotAfter: d.NotAfter, Sha256: d.SHA256})
		}
	}
	return nil
}

// samlMetadata is the IdP metadata a request gives, checked as sign-in will
// read it.
func (s *Server) samlMetadata(md string) (*samlmeta.IdP, error) {
	m, err := samlmeta.Parse([]byte(md))
	if err != nil {
		return nil, invalid("saml_metadata", err.Error())
	}
	if m.WantsSigned && s.seal.Name() == "none" {
		return nil, invalid("saml_metadata", "the identity provider wants signed AuthnRequests, which need a key in the secret store (HAGANE_BAO_ADDR), and this server has none: turn that off at the IdP")
	}
	return m, nil
}

func (s *Server) setIdpSAML(ctx context.Context, eid uuid.UUID, slug, entityID, md string) error {
	switch p, err := q(ctx).SetIdpSAML(ctx, db.SetIdpSAMLParams{EnterpriseID: eid, Slug: slug, EntityID: entityID, Metadata: md}); {
	case err != nil:
		return internalError(err)
	case p == "forbidden":
		return problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners change identity providers.")
	case p == "not_saml":
		return invalid("saml_metadata", "only a provider of kind saml has SAML metadata")
	case p == "other_entity":
		return invalid("saml_metadata", "the metadata is for entity "+entityID+", not this provider's: a provider's entity ID can't change (its people are subjects of it)")
	case p != "":
		return internalError(errors.New("set saml: " + p))
	}
	return nil
}

func enterpriseIdp(ctx context.Context, eid uuid.UUID, slug string) (db.EnterpriseIdpsRow, error) {
	rows, err := q(ctx).EnterpriseIdps(ctx, db.EnterpriseIdpsParams{EnterpriseID: eid, Slug: slug})
	if err != nil {
		return db.EnterpriseIdpsRow{}, internalError(err)
	}
	if len(rows) == 0 {
		return db.EnterpriseIdpsRow{}, problem(http.StatusNotFound, "not_found", "The enterprise has no identity provider "+slug+".")
	}
	return rows[0], nil
}

func checkScopes(scopes []string) error {
	if !slices.Contains(scopes, "openid") {
		return invalid("scopes", "the scopes must include openid")
	}
	return nil
}

func (s *Server) ListEnterpriseIdentityProviders(ctx context.Context, req api.ListEnterpriseIdentityProvidersRequestObject) (api.ListEnterpriseIdentityProvidersResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).EnterpriseIdps(ctx, db.EnterpriseIdpsParams{EnterpriseID: eid})
	if err != nil {
		return nil, internalError(err)
	}
	page := api.EnterpriseIdentityProviderPage{Items: []api.EnterpriseIdentityProvider{}}
	var md map[string]string
	for _, r := range rows {
		out := idpAPI(r)
		if out.Kind == api.IdpKindSaml && md == nil {
			sr, err := q(ctx).EnterpriseIdpsSAML(ctx, eid)
			if err != nil {
				return nil, internalError(err)
			}
			md = map[string]string{}
			for _, x := range sr {
				md[x.Slug] = x.Metadata
			}
		}
		if err := s.withSAML(ctx, eid, &out, md); err != nil {
			return nil, err
		}
		page.Items = append(page.Items, out)
	}
	return api.ListEnterpriseIdentityProviders200JSONResponse(page), nil
}

func (s *Server) GetEnterpriseIdentityProvider(ctx context.Context, req api.GetEnterpriseIdentityProviderRequestObject) (api.GetEnterpriseIdentityProviderResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	r, err := enterpriseIdp(ctx, eid, req.Idp)
	if err != nil {
		return nil, err
	}
	out := idpAPI(r)
	if err := s.withSAML(ctx, eid, &out, nil); err != nil {
		return nil, err
	}
	return api.GetEnterpriseIdentityProvider200JSONResponse(out), nil
}

func (s *Server) CreateEnterpriseIdentityProvider(ctx context.Context, req api.CreateEnterpriseIdentityProviderRequestObject) (api.CreateEnterpriseIdentityProviderResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	b := req.Body
	arg := db.CreateIdpParams{EnterpriseID: eid, Slug: b.Slug, Kind: string(b.Kind), Issuer: b.Issuer, ClientID: b.ClientId,
		SubjectClaim: b.SubjectClaim, Scopes: b.Scopes, DisplayName: b.DisplayName, AutoProvision: b.AutoProvision,
		SessionTtl: int32(b.SessionTtl), IdleTimeout: int32(b.IdleTimeout), RequiredAcr: orEmpty(b.RequiredAcr)} // #nosec G115 -- the spec bounds session_ttl and idle_timeout to 300-2592000
	if arg.Kind == "" {
		arg.Kind = "oidc"
	}
	var saml *samlmeta.IdP
	if arg.Kind != "saml" {
		if b.ClientId == "" {
			return nil, invalid("client_id", "an OIDC provider needs Hagane's client id at it")
		}
		if b.SamlMetadata != "" {
			return nil, invalid("saml_metadata", "only a provider of kind saml has SAML metadata")
		}
		if b.SamlAllowIdpInitiated || b.SamlRequireEncryptedAssertions {
			return nil, invalid("saml_allow_idp_initiated", "only a provider of kind saml has SAML options")
		}
	}
	switch arg.Kind {
	case "saml":
		// The issuer is the entity ID; there's no client, secret or scope.
		if b.ClientId != "" || b.ClientSecret != "" || b.Scopes != nil || b.TenantId != "" {
			return nil, invalid("client_id", "a SAML provider has no client id, client secret, scopes or tenant: give its saml_metadata")
		}
		if saml, err = s.samlMetadata(b.SamlMetadata); err != nil {
			return nil, err
		}
		if b.Issuer != "" && b.Issuer != saml.EntityID {
			return nil, invalid("issuer", "a SAML provider's issuer is its metadata's entity ID, "+saml.EntityID+": leave it out")
		}
		arg.Issuer, arg.Scopes = saml.EntityID, []string{}
		if arg.SubjectClaim == "" {
			arg.SubjectClaim = "nameid"
		}
	case "entra":
		// What hagane idp add --entra-tenant does: the tenant's own issuer,
		// and oid, Entra's subject (its sub is pairwise).
		tenant := strings.ToLower(b.TenantId)
		if !entraTenant.MatchString(tenant) {
			return nil, invalid("tenant_id", "an Entra provider names its tenant's id, a GUID (not common, organizations or a domain)")
		}
		if b.Issuer != "" || b.SubjectClaim != "" {
			return nil, invalid("issuer", "an Entra provider's issuer and subject claim follow from its tenant: leave them out")
		}
		arg.TenantID, arg.Issuer, arg.SubjectClaim = tenant, "https://login.microsoftonline.com/"+tenant+"/v2.0", "oid"
	default:
		if b.TenantId != "" {
			return nil, invalid("tenant_id", "only an Entra provider has a tenant")
		}
		u, err := url.Parse(b.Issuer)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
			return nil, invalid("issuer", "the issuer must be an https URL")
		}
		if strings.EqualFold(u.Hostname(), "login.microsoftonline.com") {
			return nil, invalid("issuer", "for Entra ID use kind entra, which pins the provider to your tenant")
		}
		if arg.SubjectClaim == "" {
			arg.SubjectClaim = "sub"
		}
	}
	if arg.Scopes == nil {
		arg.Scopes = []string{"openid", "profile", "email"}
	}
	if arg.Kind != "saml" {
		if err := checkScopes(arg.Scopes); err != nil {
			return nil, err
		}
	}
	if arg.SessionTtl == 0 {
		arg.SessionTtl = defaultSessionTTL
	}
	if arg.IdleTimeout == 0 {
		arg.IdleTimeout = defaultIdleTimeout
	}
	id, err := q(ctx).CreateIdp(ctx, arg)
	switch {
	case store.IsUniqueViolation(err, "") && arg.Kind == "saml":
		return nil, problem(http.StatusConflict, "already_exists", "That slug, or that entity ID, is already a provider.")
	case store.IsUniqueViolation(err, ""):
		return nil, problem(http.StatusConflict, "already_exists", "That slug, or that issuer and client id, is already a provider.")
	case store.IsCode(err, "23514"):
		return nil, invalid("issuer", "the store refused the provider's settings")
	case err != nil:
		return nil, internalError(err)
	case id == nilID:
		return nil, problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners add identity providers.")
	}
	if b.ClientSecret != "" {
		if err := s.setIdpSecret(ctx, eid, id, b.Slug, b.ClientSecret); err != nil {
			return nil, err
		}
	}
	if saml != nil {
		if err := s.setIdpSAML(ctx, eid, b.Slug, saml.EntityID, b.SamlMetadata); err != nil {
			return nil, err
		}
		if b.SamlAllowIdpInitiated || b.SamlRequireEncryptedAssertions {
			if err := setSAMLOptions(ctx, eid, b.Slug, &b.SamlAllowIdpInitiated, &b.SamlRequireEncryptedAssertions); err != nil {
				return nil, err
			}
		}
	}
	r, err := enterpriseIdp(ctx, eid, b.Slug)
	if err != nil {
		return nil, err
	}
	out := idpAPI(r)
	if err := s.withSAML(ctx, eid, &out, nil); err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "idp:"+id.String(), map[string]any{"provider": out}
	return api.CreateEnterpriseIdentityProvider201JSONResponse(out), nil
}

func (s *Server) UpdateEnterpriseIdentityProvider(ctx context.Context, req api.UpdateEnterpriseIdentityProviderRequestObject) (api.UpdateEnterpriseIdentityProviderResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	r, err := enterpriseIdp(ctx, eid, req.Idp)
	if err != nil {
		return nil, err
	}
	was := idpAPI(r)
	if err := s.withSAML(ctx, eid, &was, nil); err != nil {
		return nil, err
	}
	b := req.Body
	var saml *samlmeta.IdP
	if r.Kind == "saml" {
		if b.ClientId != nil || b.ClientSecret != nil || b.Scopes != nil {
			return nil, invalid("client_id", "a SAML provider has no client id, client secret or scopes")
		}
		if b.SamlMetadata != nil {
			if saml, err = s.samlMetadata(*b.SamlMetadata); err != nil {
				return nil, err
			}
		}
	} else if b.SamlMetadata != nil {
		return nil, invalid("saml_metadata", "only a provider of kind saml has SAML metadata")
	} else if b.SamlAllowIdpInitiated != nil || b.SamlRequireEncryptedAssertions != nil {
		return nil, invalid("saml_allow_idp_initiated", "only a provider of kind saml has SAML options")
	}
	arg := db.UpdateIdpParams{EnterpriseID: eid, Slug: r.Slug, ClientID: r.ClientID, Scopes: r.Scopes, DisplayName: r.DisplayName,
		AutoProvision: r.AutoProvision, SessionTtl: r.SessionTtl, IdleTimeout: r.IdleTimeout, RequiredAcr: r.RequiredAcr,
		Disabled: r.Disabled, At: s.now()}
	if b.ClientId != nil {
		arg.ClientID = *b.ClientId
	}
	if b.Scopes != nil {
		arg.Scopes = *b.Scopes
		if err := checkScopes(arg.Scopes); err != nil {
			return nil, err
		}
	}
	if b.DisplayName != nil {
		arg.DisplayName = *b.DisplayName
	}
	if b.AutoProvision != nil {
		arg.AutoProvision = *b.AutoProvision
	}
	if b.SessionTtl != nil {
		arg.SessionTtl = int32(*b.SessionTtl) // #nosec G115 -- the spec bounds session_ttl to 300-2592000
	}
	if b.IdleTimeout != nil {
		arg.IdleTimeout = int32(*b.IdleTimeout) // #nosec G115 -- the spec bounds idle_timeout to 300-2592000
	}
	if b.RequiredAcr != nil {
		arg.RequiredAcr = orEmpty(*b.RequiredAcr)
	}
	if b.Disabled != nil {
		arg.Disabled = *b.Disabled
	}
	ok, err := q(ctx).UpdateIdp(ctx, arg)
	switch {
	case store.IsUniqueViolation(err, ""):
		return nil, problem(http.StatusConflict, "already_exists", "That issuer and client id are already a provider.")
	case err != nil:
		return nil, internalError(err)
	case !ok:
		return nil, problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners change identity providers.")
	}
	if b.ClientSecret != nil {
		if err := s.setIdpSecret(ctx, eid, r.ID, r.Slug, *b.ClientSecret); err != nil {
			return nil, err
		}
	}
	if saml != nil {
		if err := s.setIdpSAML(ctx, eid, r.Slug, saml.EntityID, *b.SamlMetadata); err != nil {
			return nil, err
		}
	}
	if b.SamlAllowIdpInitiated != nil || b.SamlRequireEncryptedAssertions != nil {
		if err := setSAMLOptions(ctx, eid, r.Slug, b.SamlAllowIdpInitiated, b.SamlRequireEncryptedAssertions); err != nil {
			return nil, err
		}
	}
	r, err = enterpriseIdp(ctx, eid, req.Idp)
	if err != nil {
		return nil, err
	}
	out := idpAPI(r)
	if err := s.withSAML(ctx, eid, &out, nil); err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "idp:"+r.ID.String(), map[string]any{"provider": out, "was": was,
		"secret_changed": b.ClientSecret != nil}
	return api.UpdateEnterpriseIdentityProvider200JSONResponse(out), nil
}

func setSAMLOptions(ctx context.Context, eid uuid.UUID, slug string, allow, require *bool) error {
	switch p, err := q(ctx).SetSAMLOptions(ctx, db.SetSAMLOptionsParams{EnterpriseID: eid, Slug: slug, Allow: allow, Require: require}); {
	case err != nil:
		return internalError(err)
	case p == "forbidden":
		return problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners change identity providers.")
	case p != "":
		return invalid("saml_allow_idp_initiated", "only a provider of kind saml has SAML options")
	}
	return nil
}

// RotateEnterpriseIdpSamlKey makes a new service-provider key current for a
// SAML provider; the old one still decrypts for samlmeta.KeyOverlap.
func (s *Server) RotateEnterpriseIdpSamlKey(ctx context.Context, req api.RotateEnterpriseIdpSamlKeyRequestObject) (api.RotateEnterpriseIdpSamlKeyResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	r, err := enterpriseIdp(ctx, eid, req.Idp)
	if err != nil {
		return nil, err
	}
	if r.Kind != "saml" {
		return nil, invalid("idp", "only a provider of kind saml has a service-provider key")
	}
	was := idpAPI(r)
	if err := s.withSAML(ctx, eid, &was, nil); err != nil {
		return nil, err
	}
	kid, sealed, cert, err := samlmeta.NewSPKey(ctx, s.seal, r.ID, r.Slug, s.now())
	if errors.Is(err, secrets.ErrNoStore) {
		return nil, problem(http.StatusServiceUnavailable, "no_secret_store",
			"This server has no secret store to keep the key in (HAGANE_BAO_ADDR).")
	}
	if err != nil {
		slog.Error("sso: saml sp key", "idp", r.Slug, "err", err)
		return nil, problem(http.StatusServiceUnavailable, "secret_store_unavailable", "The secret store didn't answer. Try again.")
	}
	switch p, err := q(ctx).RotateSAMLKey(ctx, db.RotateSAMLKeyParams{EnterpriseID: eid, Slug: r.Slug, ID: kid,
		SealedKey: sealed, Certificate: cert, At: s.now()}); {
	case err != nil:
		return nil, internalError(err)
	case p == "forbidden":
		return nil, problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners change identity providers.")
	case p != "":
		return nil, invalid("idp", "only a provider of kind saml has a service-provider key")
	}
	out := idpAPI(r)
	if err := s.withSAML(ctx, eid, &out, nil); err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "idp:"+r.ID.String(), map[string]any{"key": kid.String(),
		"sp_certificates": out.Saml.SpCertificates, "was": was.Saml.SpCertificates}
	return api.RotateEnterpriseIdpSamlKey200JSONResponse(out), nil
}

func orgSSO(ctx context.Context, eid uuid.UUID, org string) (api.OrgSSO, error) {
	slug, err := q(ctx).OrgSso(ctx, db.OrgSsoParams{EnterpriseID: eid, Org: org})
	if err != nil {
		return api.OrgSSO{}, internalError(err)
	}
	if slug == "-" {
		return api.OrgSSO{}, problem(http.StatusNotFound, "not_found", "The enterprise has no org "+org+".")
	}
	return api.OrgSSO{Org: org, IdentityProvider: slug}, nil
}

func (s *Server) GetOrgSso(ctx context.Context, req api.GetOrgSsoRequestObject) (api.GetOrgSsoResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	out, err := orgSSO(ctx, eid, req.Org)
	if err != nil {
		return nil, err
	}
	return api.GetOrgSso200JSONResponse(out), nil
}

func (s *Server) SetOrgSso(ctx context.Context, req api.SetOrgSsoRequestObject) (api.SetOrgSsoResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	was, err := orgSSO(ctx, eid, req.Org)
	if err != nil {
		return nil, err
	}
	p, err := q(ctx).SetOrgSso(ctx, db.SetOrgSsoParams{EnterpriseID: eid, Org: req.Org, Idp: req.Body.IdentityProvider})
	if err != nil {
		return nil, internalError(err)
	}
	switch p {
	case "":
	case "forbidden":
		return nil, problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners set an org's sign-on.")
	case "no_org":
		return nil, problem(http.StatusNotFound, "not_found", "The enterprise has no org "+req.Org+".")
	case "disabled":
		return nil, invalid("identity_provider", "that provider is disabled")
	default:
		return nil, invalid("identity_provider", "the enterprise has no provider "+req.Body.IdentityProvider)
	}
	out, err := orgSSO(ctx, eid, req.Org)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.org = req.Org
	st.resource, st.detail = "org:"+req.Org, map[string]any{"identity_provider": out.IdentityProvider, "was": was.IdentityProvider}
	return api.SetOrgSso200JSONResponse(out), nil
}

// sealSecret seals a secret the API was given for table.column of row
// id: 503 no_secret_store without a store, so none is kept in the clear.
func (s *Server) sealSecret(ctx context.Context, table, column string, id uuid.UUID, v string) (string, error) {
	out, err := s.seal.Seal(ctx, v, secrets.AAD(table, column, id.String()))
	if errors.Is(err, secrets.ErrNoStore) {
		return "", problem(http.StatusServiceUnavailable, "no_secret_store",
			"This server has no secret store to keep the secret in (HAGANE_BAO_ADDR).")
	}
	if errors.Is(err, secrets.ErrTenantKeyUnavailable) {
		return "", tenantKeyUnavailable()
	}
	if err != nil {
		slog.Error("secrets: seal", "table", table, "err", err)
		return "", problem(http.StatusServiceUnavailable, "secret_store_unavailable", "The secret store didn't answer. Try again.")
	}
	return out, nil
}

func (s *Server) setIdpSecret(ctx context.Context, eid, id uuid.UUID, slug, v string) error {
	sealed := ""
	if v != "" {
		var err error
		if sealed, err = s.sealSecret(ctx, "identity_providers", "client_secret", id, v); err != nil {
			return err
		}
	}
	ok, err := q(ctx).SetIdpSecret(ctx, db.SetIdpSecretParams{EnterpriseID: eid, Slug: slug, Sealed: sealed})
	if err != nil {
		return internalError(err)
	}
	if !ok {
		return problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners change identity providers.")
	}
	return nil
}

// ssoRequired is the refusal of a request that hasn't met the org's
// single sign-on.
// It's an address outside the org's IP allowlist when slug is "!ip".
func ssoRequired(slug string) *Problem {
	if slug == "!ip" {
		return problem(http.StatusForbidden, "ip_not_allowed", "Your address isn't on this organization's IP allowlist.")
	}
	if slug == "!frozen" {
		return problem(http.StatusForbidden, "frozen",
			"The organization's owners have frozen your account or this credential in it. Your security page (/settings/security) says why, and how to appeal.")
	}
	if why, ok := strings.CutPrefix(slug, "!token:"); ok {
		return tokenPolicyRefused(why)
	}
	p := problem(http.StatusForbidden, "sso_required",
		"This org requires signing in with "+slug+": /login/"+slug+" (or, for a token, an identity there).")
	p.SignIn = "/login/" + slug
	return p
}
