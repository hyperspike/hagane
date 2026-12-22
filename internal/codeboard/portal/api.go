package portal

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/portal/apigen"
	"github.com/hyperspike/hagane/internal/codeboard/telemetry"
)

// The JSON API behind the web UI (api/openapi.yaml, docs/decisions/web-ui.md).
// It is mounted at <base>/api/v1 so the session cookie, whose path is the
// base path, reaches it. Callers authenticate in one of two ways:
//
//   - The portal session cookie. Every state-changing request also carries
//     the session's CSRF token in X-CSRF-Token and passes the Origin and
//     Sec-Fetch-Site check, as the server-rendered forms did. Only these
//     callers count as a browser review (memory.AuthPortal).
//   - A personal access token as a bearer token, for GET requests only
//     (reads and exports from scripts). A bearer token is never ambient, so
//     it needs no CSRF token, and it can never approve anything.

// APIPrefix is where the API is mounted below the portal base path.
const APIPrefix = "/api/v1"

// csrfHeader carries the session's CSRF token on state-changing requests.
const csrfHeader = "X-CSRF-Token"

type callerKey struct{}

// caller is the authenticated API caller.
type caller struct {
	p      memory.Principal
	sess   Session // zero for bearer callers
	bearer bool
}

func callerFrom(ctx context.Context) caller {
	c, _ := ctx.Value(callerKey{}).(caller)
	return c
}

// apiError is an error with an HTTP status and a stable code, for failures
// the API raises itself (rather than the services).
type apiError struct {
	status int
	code   apigen.ErrorError
	msg    string
}

func (e *apiError) Error() string { return e.msg }

func apiErr(status int, code apigen.ErrorError, msg string) error {
	return &apiError{status: status, code: code, msg: msg}
}

// apiHandler builds the API's handler.
func (p *Portal) apiHandler() http.Handler {
	srv := &apiServer{p: p}
	strict := apigen.NewStrictHandlerWithOptions(srv, nil, apigen.StrictHTTPServerOptions{
		RequestErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			p.writeAPIError(w, r, apiErr(http.StatusBadRequest, apigen.ErrorErrorInvalid, "The request body is not valid JSON for this operation."))
		},
		ResponseErrorHandlerFunc: p.writeAPIError,
	})
	mux := http.NewServeMux()
	h := apigen.HandlerWithOptions(strict, apigen.StdHTTPServerOptions{
		BaseURL:    p.base + APIPrefix,
		BaseRouter: mux,
		ErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			var pe *apigen.InvalidParamFormatError
			if errors.As(err, &pe) && pe.ParamName == "id" {
				// A malformed id is as unknown as a hidden one.
				p.writeAPIError(w, r, memory.ErrNotFound)
				return
			}
			p.writeAPIError(w, r, apiErr(http.StatusBadRequest, apigen.ErrorErrorInvalid, err.Error()))
		},
	})
	// Paths under the prefix that match no operation.
	mux.HandleFunc(p.base+APIPrefix+"/", func(w http.ResponseWriter, r *http.Request) {
		p.writeAPIError(w, r, memory.ErrNotFound)
	})
	return p.apiAuth(h)
}

// apiAuth authenticates the caller, applies the per-caller rate limit and
// CSRF rules, and records attribution.
func (p *Portal) apiAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				p.log.Error("portal api panic", "panic", fmt.Sprint(rec), "request_id", memory.RequestID(r.Context()))
				p.writeAPIError(w, r, errors.New("panic"))
			}
		}()
		p.apiHeaders(w)
		safe := r.Method == http.MethodGet || r.Method == http.MethodHead
		var c caller
		if tok, ok := bearerToken(r); ok {
			if !safe {
				p.writeAPIError(w, r, apiErr(http.StatusForbidden, apigen.ErrorErrorForbidden,
					"Bearer tokens can only read. Sign in to the portal to make changes."))
				return
			}
			pr, _, err := p.o.PATs.Authenticate(r.Context(), tok)
			if err != nil {
				if p.o.Failures != nil {
					p.o.Failures.Record(r.Context(), "portal_api_token", "invalid_token")
				}
				// Failures spend the sign-in limiter of the client address.
				if ok, wait := p.loginLim.Allow(p.clientKey(r)); !ok {
					w.Header().Set("Retry-After", fmt.Sprint(int(wait.Seconds())+1))
					p.writeAPIError(w, r, memory.ErrRateLimited)
					return
				}
				p.writeAPIError(w, r, apiErr(http.StatusUnauthorized, apigen.ErrorErrorUnauthenticated, "That token was not accepted."))
				return
			}
			if ok, wait := p.limiter.Allow("pat|" + pr.ID.String()); !ok {
				w.Header().Set("Retry-After", fmt.Sprint(int(wait.Seconds())+1))
				p.writeAPIError(w, r, memory.ErrRateLimited)
				return
			}
			c = caller{p: pr, bearer: true}
		} else {
			ck, err := r.Cookie(p.cookieName())
			if err != nil {
				p.writeAPIError(w, r, apiErr(http.StatusUnauthorized, apigen.ErrorErrorUnauthenticated, "Sign in to continue."))
				return
			}
			// A live stream, and EventSource reconnecting it, is not a
			// person using the portal: it never extends the idle timeout.
			lookup := p.sess.lookup
			if r.URL.Path == p.base+APIPrefix+streamPath {
				lookup = p.sess.peek
			}
			sess, err := lookup(r.Context(), ck.Value)
			if err != nil {
				if !errors.Is(err, ErrNoSession) {
					p.log.Error("session lookup", "err", err)
				}
				p.clearSessionCookie(w)
				p.writeAPIError(w, r, apiErr(http.StatusUnauthorized, apigen.ErrorErrorUnauthenticated, "Your session ended. Sign in again."))
				return
			}
			if ok, wait := p.limiter.Allow(sess.Hash); !ok {
				w.Header().Set("Retry-After", fmt.Sprint(int(wait.Seconds())+1))
				p.writeAPIError(w, r, memory.ErrRateLimited)
				return
			}
			pr, err := p.o.Identities.Principal(r.Context(), sess.Principal)
			if err != nil {
				// Disabled or removed principal: end the session.
				_ = p.sess.revoke(r.Context(), sess.Hash)
				p.clearSessionCookie(w)
				p.writeAPIError(w, r, apiErr(http.StatusUnauthorized, apigen.ErrorErrorUnauthenticated, "Sign in again."))
				return
			}
			pr.AuthMethod = memory.AuthPortal
			pr.OrgID = p.sessionOrg(r.Context(), sess)
			sess.OrgID = pr.OrgID
			if !safe {
				if err := p.checkOrigin(r); err != nil || !csrfHeaderOK(r, sess.CSRF) {
					p.log.Warn("csrf rejected", "path", r.URL.Path, "request_id", memory.RequestID(r.Context()))
					p.writeAPIError(w, r, apiErr(http.StatusForbidden, apigen.ErrorErrorCsrf,
						"This request was not sent from a page we served to you, or the page is out of date. Reload and try again."))
					return
				}
			}
			c = caller{p: pr, sess: sess}
		}
		channel := "portal"
		if c.bearer {
			channel = "portal_api"
		}
		ctx := memory.WithAttribution(r.Context(), memory.Attribution{Channel: channel, AuthMethod: c.p.AuthMethod,
			RequestID: memory.RequestID(r.Context()), ServerVersion: p.o.ServerVersion, TraceID: telemetry.TraceID(r.Context())})
		next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, callerKey{}, c)))
	})
}

func bearerToken(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	if h == "" {
		return "", false
	}
	scheme, tok, ok := strings.Cut(h, " ")
	if !ok || !strings.EqualFold(scheme, "bearer") {
		return "", true // present but malformed: reject as a bad token
	}
	return strings.TrimSpace(tok), true
}

func csrfHeaderOK(r *http.Request, want string) bool {
	got := r.Header.Get(csrfHeader)
	return got != "" && want != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// apiHeaders are the portal's security headers with a CSP for JSON: an
// API response is never a document, so it may load nothing.
func (p *Portal) apiHeaders(w http.ResponseWriter) {
	p.securityHeaders(w)
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'")
}

// writeAPIError maps an error to the Error schema. Messages never include
// identifiers or scope names from the failed lookup.
func (p *Portal) writeAPIError(w http.ResponseWriter, r *http.Request, err error) {
	var (
		ae        *apiError
		conflict  *memory.ConflictError
		valid     *memory.ValidationError
		secret    *memory.SecretError
		ambiguous *codegraph.AmbiguousError
		unavail   *codegraph.ErrSourceUnavailable
	)
	status, body := http.StatusInternalServerError, apigen.Error{Error: apigen.ErrorErrorInternal,
		Message: "The request failed. Quote the request ID if you report it."}
	switch {
	case errors.As(err, &ae):
		status, body.Error, body.Message = ae.status, ae.code, ae.msg
	case errors.Is(err, memory.ErrNotFound):
		status, body.Error, body.Message = http.StatusNotFound, apigen.ErrorErrorNotFound, "This does not exist, or you do not have access to it."
	case errors.Is(err, memory.ErrForbidden), errors.Is(err, memory.ErrInherited), errors.Is(err, memory.ErrBrowserReviewRequired):
		status, body.Error, body.Message = http.StatusForbidden, apigen.ErrorErrorForbidden, "Your role does not allow this action here."
	case errors.As(err, &conflict):
		status, body.Error, body.Message = http.StatusConflict, apigen.ErrorErrorConflict,
			"Someone changed this memory after you opened it, so your action was not applied. Reload the memory, review the new revision, and try again."
	case errors.Is(err, memory.ErrPromotionStale):
		status, body.Error, body.Message = http.StatusConflict, apigen.ErrorErrorStale,
			"The source memory changed or lost its approval since this request was submitted. Resubmit it from the source scope."
	case errors.Is(err, memory.ErrPromotionClosed):
		status, body.Error, body.Message = http.StatusConflict, apigen.ErrorErrorClosed, "This promotion request was already decided or withdrawn."
	case errors.Is(err, memory.ErrNotActive):
		status, body.Error, body.Message = http.StatusConflict, apigen.ErrorErrorNotActive, "This memory is archived or superseded."
	case errors.As(err, &secret):
		status, body.Error, body.Message = http.StatusUnprocessableEntity, apigen.ErrorErrorSecret, secret.Error()
	case errors.As(err, &valid):
		status, body.Error, body.Message = http.StatusBadRequest, apigen.ErrorErrorInvalid, valid.Error()
	case errors.As(err, &ambiguous):
		status, body.Error, body.Message = http.StatusConflict, apigen.ErrorErrorAmbiguous, ambiguous.Error()
		body.Candidates = ambiguous.Candidates
	case errors.As(err, &unavail):
		status, body.Error, body.Message = http.StatusConflict, apigen.ErrorErrorUnavailable, unavail.Error()
	case errors.Is(err, memory.ErrRateLimited):
		status, body.Error, body.Message = http.StatusTooManyRequests, apigen.ErrorErrorRateLimited, "Too many requests. Wait a moment and try again."
	case errors.Is(err, context.Canceled):
		return
	default:
		p.log.Error("portal api request failed", "err", err, "path", r.URL.Path, "request_id", memory.RequestID(r.Context()))
	}
	body.RequestId = memory.RequestID(r.Context())
	writeJSON(w, status, body)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// apiServer implements the generated strict interface.
type apiServer struct{ p *Portal }

var _ apigen.StrictServerInterface = (*apiServer)(nil)

// principal is the caller's principal (set by apiAuth).
func principal(ctx context.Context) memory.Principal { return callerFrom(ctx).p }
