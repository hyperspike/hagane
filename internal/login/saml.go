package login

import (
	"context"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/beevik/etree"
	"github.com/crewjam/saml"
	"github.com/google/uuid"
	dsig "github.com/russellhaering/goxmldsig"

	"github.com/hyperspike/hagane/internal/login/samlmeta"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// SAML sign-in: Hagane is the service provider. The AuthnRequest goes by
// HTTP-Redirect, signed with the provider's own key (samlkey.go) when
// there's a secret store to keep one, and the Response comes back by
// HTTP-POST to the assertion consumer service. The Response or each
// assertion must be signed with a certificate in the IdP's metadata; it
// must answer this browser's request (InResponseTo, and the RelayState is
// the state cookie), be meant for Hagane (audience, destination,
// recipient) and still be valid; and an assertion signs in once. An
// assertion may be encrypted to the provider's key, and must be when the
// provider says so. An unsolicited Response (IdP-initiated) is taken only
// when the provider allows it. Single logout goes both ways (slo.go).
// Artifacts aren't taken.

// samlStateCookie is the state for SAML: the IdP's answer is a cross-site
// POST, which carries no SameSite=Lax cookie.
const samlStateCookie = "__Host-login-saml"

// maxSAMLForm bounds the posted Response.
const maxSAMLForm = 1 << 20

// sp is Hagane as the service provider to the IdP m (nil for only its own
// metadata), with the provider's keys, current first (none without a
// secret store).
func (h *Handler) sp(slug string, m *samlmeta.IdP, keys []spKey) *saml.ServiceProvider {
	entity, acs := samlmeta.SPPaths(slug)
	mu, _ := url.Parse(h.opt.BaseURL + entity)
	au, _ := url.Parse(h.opt.BaseURL + acs)
	su, _ := url.Parse(h.opt.BaseURL + samlmeta.SLOPath(slug))
	sp := &saml.ServiceProvider{EntityID: mu.String(), MetadataURL: *mu, AcsURL: *au, SloURL: *su,
		// The subject is a NameID the IdP keeps, or an attribute:
		// unspecified lets it send the one it's set up to (not transient).
		AuthnNameIDFormat:                saml.UnspecifiedNameIDFormat,
		AssertionConsumerServiceBindings: []string{saml.HTTPPostBinding},
		Clock:                            dsig.NewFakeClockAt(h.now()),
		HTTPClient:                       h.opt.HTTPClient,
		MetadataValidDuration:            48 * time.Hour,
		// Decrypting CBC that nothing authenticated is what XML
		// Encryption's padding oracles need.
		RequireSignedResponseForCBC: true,
		LogoutBindings:              []string{saml.HTTPRedirectBinding, saml.HTTPPostBinding},
	}
	if m != nil {
		sp.IDPMetadata = m.Descriptor
	}
	if len(keys) > 0 {
		sp.Key, sp.Certificate = keys[0].key, keys[0].cert
		sp.SignatureMethod = dsig.RSASHA256SignatureMethod
		for _, k := range keys[1:] {
			sp.DecryptionKeys = append(sp.DecryptionKeys, k.key)
		}
	}
	return sp
}

// samlIdP is the provider's metadata, or the reason it can't sign anyone in.
func (h *Handler) samlIdP(w http.ResponseWriter, r *http.Request) (*samlmeta.IdP, bool) {
	md, err := h.q.SAMLMetadata(r.Context(), r.PathValue("idp"))
	if err != nil {
		fail(w, err)
		return nil, false
	}
	m, err := samlmeta.Parse([]byte(md))
	if err != nil {
		slog.Error("login: saml metadata", "idp", r.PathValue("idp"), "err", err)
		http.Error(w, "The sign-in provider is misconfigured. Tell an administrator.", http.StatusBadGateway)
		return nil, false
	}
	return m, true
}

func (h *Handler) samlBegin(w http.ResponseWriter, r *http.Request, idp db.IdentityProviderRow, session *string) {
	m, ok := h.samlIdP(w, r)
	if !ok {
		return
	}
	keys, err := h.spKeys(r.Context(), idp.ID, r.PathValue("idp"))
	if err != nil {
		fail(w, err)
		return
	}
	if m.WantsSigned && len(keys) == 0 {
		http.Error(w, "The sign-in provider wants signed requests, and this server has no secret store for the key. Tell an administrator.", http.StatusBadGateway)
		return
	}
	sp := h.sp(r.PathValue("idp"), m, keys)
	if len(idp.RequiredAcr) > 0 {
		// Ask for what will be required; the assertion's is checked.
		sp.RequestedAuthnContext = &saml.RequestedAuthnContext{Comparison: "exact", AuthnContextClassRefs: idp.RequiredAcr}
	}
	req, err := sp.MakeAuthenticationRequest(m.SSOURL, saml.HTTPRedirectBinding, saml.HTTPPostBinding)
	if err != nil {
		fail(w, err)
		return
	}
	state := random()
	// The request's ID is kept as the nonce: the Response must answer it.
	stepUp, err := h.beginStateFor(r.Context(), db.LoginBeginParams{StateHash: hash(state), ProviderID: idp.ID,
		Nonce: req.ID, Verifier: "", ReturnTo: returnTo(r.URL.Query().Get("return_to")),
		ExpiresAt: h.now().Add(stateTTL)}, session)
	if err != nil {
		fail(w, err)
		return
	}
	if stepUp {
		// Authenticate the person now, not from the IdP's session: the
		// assertion's AuthnInstant then says when.
		force := true
		req.ForceAuthn = &force
	}
	u, err := req.Redirect(state, sp)
	if err != nil {
		fail(w, err)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: samlStateCookie, Value: state, Path: "/", MaxAge: int(stateTTL / time.Second), // #nosec G124 -- Secure and HttpOnly; SameSite=None because the IdP's answer is a cross-site POST
		Secure: true, HttpOnly: true, SameSite: http.SameSiteNoneMode})
	http.Redirect(w, r, u.String(), http.StatusFound)
}

func (h *Handler) samlACS(w http.ResponseWriter, r *http.Request) {
	idp, ok := h.idp(w, r)
	if !ok {
		return
	}
	if idp.Kind != "saml" {
		http.Error(w, "No such SAML sign-in provider.", http.StatusNotFound)
		return
	}
	ev := event{h: h, r: r, provider: idp.ID, idp: r.PathValue("idp")}
	r.Body = http.MaxBytesReader(w, r.Body, maxSAMLForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "The sign-in provider's answer is too big or malformed.", http.StatusBadRequest)
		return
	}
	opts, err := h.q.SAMLOptions(r.Context(), ev.idp)
	if err != nil {
		fail(w, err)
		return
	}
	ck, err := r.Cookie(samlStateCookie)
	http.SetCookie(w, &http.Cookie{Name: samlStateCookie, Path: "/", MaxAge: -1, Secure: true, HttpOnly: true, SameSite: http.SameSiteNoneMode}) // #nosec G124 -- Secure and HttpOnly; SameSite=None because the IdP's answer is a cross-site POST
	relay := r.PostForm.Get("RelayState")
	// An answer to no request of this browser's is IdP-initiated: taken
	// only where the provider allows it, and then it answers no request.
	unsolicited := err != nil || ck.Value == "" || ck.Value != relay
	var st db.LoginTakeRow
	switch {
	case unsolicited && !opts.AllowIdpInitiated:
		ev.failed(w, "state_mismatch", "", "This sign-in was not started in this browser. Start again.")
		return
	case unsolicited:
		ev.idpInitiated = true
		st = db.LoginTakeRow{ProviderID: idp.ID, ReturnTo: relayReturn(relay)}
	default:
		st, err = h.takeState(r.Context(), hash(ck.Value))
		if store.NotFound(err) || (err == nil && st.ProviderID != idp.ID) {
			ev.failed(w, "state_expired", "", "This sign-in expired. Start again.")
			return
		}
		if err != nil {
			fail(w, err)
			return
		}
	}
	if r.PostForm.Get("SAMLart") != "" || r.PostForm.Get("SAMLResponse") == "" {
		ev.failed(w, "bad_assertion", "", "The sign-in provider's answer must be a SAMLResponse posted here (not an artifact).")
		return
	}
	m, ok := h.samlIdP(w, r)
	if !ok {
		return
	}
	keys, err := h.spKeys(r.Context(), idp.ID, ev.idp)
	if err != nil {
		fail(w, err)
		return
	}
	if opts.RequireEncrypted && !encryptedOnly(r.PostForm.Get("SAMLResponse")) {
		ev.failed(w, "not_encrypted", "", "The sign-in provider must encrypt its assertions to Hagane: this one wasn't.")
		return
	}
	sp := h.sp(ev.idp, m, keys)
	sp.ReplayCache = replayCache{h: h, ctx: r.Context(), provider: idp.ID}
	var asked []string
	if unsolicited {
		sp.AllowIDPInitiated = true
	} else {
		asked = []string{st.Nonce}
	}
	a, err := sp.ParseResponse(r, asked)
	if err != nil {
		var ire *saml.InvalidResponseError
		if errors.As(err, &ire) {
			err = ire.PrivateErr
		}
		slog.Warn("login: saml response", "idp", ev.idp, "err", err)
		reason := "bad_assertion"
		if errors.Is(err, saml.ErrAssertionReplayed) {
			reason = "replayed"
		}
		ev.failed(w, reason, "", "The sign-in provider's answer didn't verify.")
		return
	}
	p := samlProfile(a)
	subject, ok := samlSubject(a, idp.SubjectClaim)
	if !ok {
		what := "NameID"
		if idp.SubjectClaim != "" && idp.SubjectClaim != "nameid" {
			what = idp.SubjectClaim + " attribute"
		}
		ev.failed(w, "no_subject", p.login, "The sign-in provider's answer has no "+what+".")
		return
	}
	p.subject = subject
	if a.Subject != nil && a.Subject.NameID != nil {
		p.samlNameID = strings.TrimSpace(a.Subject.NameID.Value)
	}
	for _, s := range a.AuthnStatements {
		if s.SessionIndex != "" {
			p.samlSessionIndex = s.SessionIndex
			break
		}
	}
	ev.subject, ev.acr = subject, p.acr
	if len(idp.RequiredAcr) > 0 && !slices.Contains(idp.RequiredAcr, p.acr) {
		ev.failed(w, "acr_insufficient", p.login, "Sign in again with a stronger method: this provider requires one.")
		return
	}
	for _, s := range a.AuthnStatements {
		if !s.AuthnInstant.IsZero() {
			p.authTime = s.AuthnInstant.UTC()
			break
		}
	}
	// 303: the browser follows a POST's answer with a GET.
	if st.StepUpCredential != uuid.Nil {
		h.finishStepUp(w, r, &ev, idp, st, p, http.StatusSeeOther)
		return
	}
	h.finish(w, r, &ev, idp, st.ReturnTo, p, http.StatusSeeOther)
}

// samlMetadata is Hagane's service-provider metadata for the provider, to
// load into the IdP.
func (h *Handler) samlMetadata(w http.ResponseWriter, r *http.Request) {
	idp, ok := h.idp(w, r)
	if !ok {
		return
	}
	if idp.Kind != "saml" {
		http.Error(w, "No such SAML sign-in provider.", http.StatusNotFound)
		return
	}
	keys, err := h.spKeys(r.Context(), idp.ID, r.PathValue("idp"))
	if err != nil {
		fail(w, err)
		return
	}
	b, err := xml.MarshalIndent(h.sp(r.PathValue("idp"), nil, keys).Metadata(), "", "  ")
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/samlmetadata+xml")
	_, _ = w.Write(append([]byte(xml.Header), b...))
}

// replayCache keeps each assertion's ID in the store until it expires.
type replayCache struct {
	h        *Handler
	ctx      context.Context
	provider uuid.UUID
}

func (c replayCache) Consume(id string, expires time.Time) error {
	fresh, err := c.h.consumeAssertion(c.ctx, c.provider, id, expires)
	if err != nil {
		return err
	}
	if !fresh {
		return saml.ErrAssertionReplayed
	}
	return nil
}

// The attributes Hagane reads a login, a name and an email from, by the
// names IdPs commonly give them (their own, LDAP's OIDs, and ADFS and
// Entra's claim URIs); the first one present wins.
var (
	loginAttrs = []string{"login", "username", "preferred_username", "uid", "urn:oid:0.9.2342.19200300.100.1.1"}
	nameAttrs  = []string{"displayName", "name", "cn", "urn:oid:2.16.840.1.113730.3.1.241", "urn:oid:2.5.4.3",
		"http://schemas.microsoft.com/identity/claims/displayname"}
	emailAttrs = []string{"email", "mail", "emailAddress", "urn:oid:0.9.2342.19200300.100.1.3",
		"http://schemas.xmlsoap.org/ws/2005/05/identity/claims/emailaddress"}
)

// attr is the first value of the first of names the assertion has.
func attr(a *saml.Assertion, names ...string) string {
	for _, n := range names {
		for _, st := range a.AttributeStatements {
			for _, at := range st.Attributes {
				if (at.Name == n || at.FriendlyName == n) && len(at.Values) > 0 {
					if v := strings.TrimSpace(at.Values[0].Value); v != "" {
						return v
					}
				}
			}
		}
	}
	return ""
}

// samlProfile is what the assertion says of the person, but their subject.
func samlProfile(a *saml.Assertion) profile {
	p := profile{login: attr(a, loginAttrs...), name: attr(a, nameAttrs...), email: attr(a, emailAttrs...)}
	if len(p.email) > 254 || !strings.Contains(p.email, "@") {
		p.email = ""
	}
	for _, s := range a.AuthnStatements {
		if c := s.AuthnContext.AuthnContextClassRef; c != nil && c.Value != "" {
			p.acr = strings.TrimSpace(c.Value)
			break
		}
	}
	return p
}

// samlSubject is the person's subject at the IdP: the assertion's NameID,
// or the attribute the provider names instead (subject_claim), so it
// matches the externalId SCIM provisioned. A transient NameID changes at
// every sign-in, so it's no subject.
func samlSubject(a *saml.Assertion, claim string) (string, bool) {
	if claim != "" && claim != "nameid" {
		v := attr(a, claim)
		return v, v != ""
	}
	if a.Subject == nil || a.Subject.NameID == nil || a.Subject.NameID.Format == string(saml.TransientNameIDFormat) {
		return "", false
	}
	v := strings.TrimSpace(a.Subject.NameID.Value)
	return v, v != ""
}

// relayReturn is where an IdP-initiated sign-in goes after: its RelayState
// when that's a path on Hagane, else home.
func relayReturn(relay string) string {
	if strings.HasPrefix(relay, "/") && !strings.HasPrefix(relay, "//") && !strings.HasPrefix(relay, "/\\") {
		return returnTo(relay)
	}
	return "/"
}

// encryptedOnly says the Response carries its assertions encrypted, and
// none in the clear.
func encryptedOnly(form string) bool {
	raw, err := base64.StdEncoding.DecodeString(form)
	if err != nil {
		return false
	}
	doc := etree.NewDocument()
	if doc.ReadFromBytes(raw) != nil || doc.Root() == nil {
		return false
	}
	enc := false
	for _, el := range doc.Root().ChildElements() {
		switch el.Tag {
		case "Assertion":
			return false
		case "EncryptedAssertion":
			enc = true
		}
	}
	return enc
}
