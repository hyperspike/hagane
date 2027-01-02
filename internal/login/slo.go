package login

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/crewjam/saml"

	"github.com/hyperspike/hagane/internal/login/samlmeta"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// SAML single logout, both ways, by the HTTP-Redirect binding out and
// either binding in (docs/design/saml-and-ssh-certificates.md, decision 5):
//
//   - Hagane first: POST /logout of a session a SAML provider signed in
//     signs it out here, then answers {"redirect": …}, the IdP's
//     single logout service with a signed LogoutRequest naming the
//     NameID and SessionIndex it signed in with. The IdP's LogoutResponse
//     comes back to /login/{idp}/saml/slo, which checks it answers this
//     browser's request and sends the browser home.
//   - The IdP first: a signed LogoutRequest at /login/{idp}/saml/slo ends
//     the provider's sessions for its NameID (those with its
//     SessionIndexes, when it names any), and Hagane answers with a
//     signed LogoutResponse.
//
// Without a key to sign with, or a single logout service in the IdP's
// metadata, signing out is only Hagane's.

const (
	sloCookie = "__Host-login-slo"
	sloTTL    = 10 * time.Minute
)

// samlLogoutURL is where to send the browser to sign the SAML session s
// out at its IdP too, or "" when it can't be.
func (h *Handler) samlLogoutURL(w http.ResponseWriter, r *http.Request, s db.SessionSAMLRow) string {
	md, err := h.q.SAMLMetadata(r.Context(), s.Slug)
	if err != nil {
		if !store.NotFound(err) {
			slog.Error("login: slo metadata", "idp", s.Slug, "err", err)
		}
		return ""
	}
	m, err := samlmeta.Parse([]byte(md))
	if err != nil {
		slog.Error("login: saml metadata", "idp", s.Slug, "err", err)
		return ""
	}
	keys, err := h.spKeys(r.Context(), s.ProviderID, s.Slug)
	if err != nil || len(keys) == 0 {
		if err != nil {
			slog.Error("login: saml sp keys", "idp", s.Slug, "err", err)
		}
		return "" // IdPs refuse unsigned LogoutRequests
	}
	sp := h.sp(s.Slug, m, keys)
	loc := sp.GetSLOBindingLocation(saml.HTTPRedirectBinding)
	if loc == "" {
		return ""
	}
	var opts []saml.LogoutRequestOption
	if s.SessionIndex != "" {
		opts = append(opts, saml.WithSessionIndex(s.SessionIndex))
	}
	req, err := sp.MakeLogoutRequest(loc, s.NameID, opts...)
	if err != nil {
		slog.Error("login: saml logout request", "idp", s.Slug, "err", err)
		return ""
	}
	u, err := sp.RedirectLogoutRequestURL(req, "")
	if err != nil {
		slog.Error("login: saml logout request", "idp", s.Slug, "err", err)
		return ""
	}
	// The answer is a cross-site redirect or form post: SameSite=None.
	http.SetCookie(w, &http.Cookie{Name: sloCookie, Value: s.Slug + " " + req.ID, Path: "/", MaxAge: int(sloTTL.Seconds()), // #nosec G124 -- Secure and HttpOnly; SameSite=None because the IdP's answer is cross-site
		Secure: true, HttpOnly: true, SameSite: http.SameSiteNoneMode})
	return u.String()
}

// logoutRedirect answers POST /logout with where the browser goes next.
func logoutRedirect(w http.ResponseWriter, u string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]string{"redirect": u})
}

// samlSLO is /login/{idp}/saml/slo: the IdP's LogoutRequest, or its
// LogoutResponse to Hagane's.
func (h *Handler) samlSLO(w http.ResponseWriter, r *http.Request) {
	idp, ok := h.idp(w, r)
	if !ok {
		return
	}
	if idp.Kind != "saml" {
		http.Error(w, "No such SAML sign-in provider.", http.StatusNotFound)
		return
	}
	slug := r.PathValue("idp")
	r.Body = http.MaxBytesReader(w, r.Body, maxSAMLForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "The sign-in provider's message is too big or malformed.", http.StatusBadRequest)
		return
	}
	m, ok := h.samlIdP(w, r)
	if !ok {
		return
	}
	keys, err := h.spKeys(r.Context(), idp.ID, slug)
	if err != nil {
		fail(w, err)
		return
	}
	sp := h.sp(slug, m, keys)
	if r.Form.Get("SAMLRequest") != "" {
		h.samlLogoutRequest(w, r, idp, sp)
		return
	}
	if r.Form.Get("SAMLResponse") == "" {
		http.Error(w, "Expected a SAML LogoutRequest or LogoutResponse.", http.StatusBadRequest)
		return
	}
	// The IdP's answer to Hagane's request: the session is signed out
	// already, so whatever it says, the browser goes home.
	ck, err := r.Cookie(sloCookie)
	http.SetCookie(w, &http.Cookie{Name: sloCookie, Path: "/", MaxAge: -1, Secure: true, HttpOnly: true, SameSite: http.SameSiteNoneMode}) // #nosec G124 -- Secure and HttpOnly; SameSite=None because the IdP's answer is cross-site
	var asked []string
	if err == nil {
		if s, id, ok := cut(ck.Value); ok && s == slug {
			asked = []string{id}
		}
	}
	if len(asked) == 0 {
		slog.Warn("login: saml logout response to no request of this browser's", "idp", slug)
	} else if resp, err := sp.ParseLogoutResponse(r, asked); err != nil {
		slog.Warn("login: saml logout response", "idp", slug, "err", privateErr(err))
	} else if resp.Status.StatusCode.Value != saml.StatusSuccess {
		slog.Warn("login: saml logout refused", "idp", slug, "status", resp.Status.StatusCode.Value)
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// samlLogoutRequest ends the sessions the IdP's LogoutRequest names, and
// answers it.
func (h *Handler) samlLogoutRequest(w http.ResponseWriter, r *http.Request, idp db.IdentityProviderRow, sp *saml.ServiceProvider) {
	slug := r.PathValue("idp")
	sp.ReplayCache = logoutReplay{replayCache{h: h, ctx: r.Context(), provider: idp.ID}}
	req, err := sp.ValidateLogoutRequest(r)
	if err != nil {
		slog.Warn("login: saml logout request", "idp", slug, "err", privateErr(err))
		http.Error(w, "The sign-in provider's logout request didn't verify.", http.StatusBadRequest)
		return
	}
	if req.NameID == nil || req.NameID.Value == "" {
		http.Error(w, "The logout request names no one.", http.StatusBadRequest)
		return
	}
	indexes := []string{}
	for _, s := range req.AllSessionIndexes() {
		if s.Value != "" {
			indexes = append(indexes, s.Value)
		}
	}
	ended, err := h.q.SAMLLogout(r.Context(), db.SAMLLogoutParams{ProviderID: idp.ID, NameID: req.NameID.Value,
		SessionIndexes: indexes, At: h.now()})
	if err != nil {
		fail(w, err)
		return
	}
	for _, e := range ended {
		ev := event{h: h, r: r, provider: idp.ID, idp: slug, login: e.Login, credential: e.CredentialID}
		if err := ev.record("auth.logout", map[string]any{"reason": "saml_logout"}); err != nil {
			fail(w, err)
			return
		}
	}
	// This browser came from the IdP; its session cookie, if one of those,
	// is no use now.
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/", MaxAge: -1, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	if sp.GetSLOBindingLocation(saml.HTTPRedirectBinding) == "" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("You are signed out of Hagane.\n"))
		return
	}
	u, err := sp.MakeRedirectLogoutResponse(req.ID, r.Form.Get("RelayState"))
	if err != nil {
		fail(w, err)
		return
	}
	http.Redirect(w, r, u.String(), http.StatusSeeOther) // #nosec G710 -- the IdP's SLO location from its configured metadata
}

// logoutReplay keeps LogoutRequests' IDs apart from assertions'.
type logoutReplay struct{ replayCache }

func (c logoutReplay) Consume(id string, expires time.Time) error {
	return c.replayCache.Consume("logout:"+id, expires)
}

// privateErr is what an invalid SAML message's error says for the log.
func privateErr(err error) error {
	var ire *saml.InvalidResponseError
	if errors.As(err, &ire) && ire.PrivateErr != nil {
		return ire.PrivateErr
	}
	return err
}

// cut splits the logout cookie: the provider's slug, then the request ID.
func cut(v string) (slug, id string, ok bool) {
	slug, id, ok = strings.Cut(v, " ")
	return slug, id, ok && slug != "" && id != ""
}
