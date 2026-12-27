package server

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// What Git LFS and the registry share: protocols that aren't the API's,
// whose requests still act as a Hagane credential, checked in Postgres.

// headerSecret is the secret in r's Authorization header: a bearer token,
// or Basic's as basicSecret finds it. ok is false for any
// other. Never a cookie's: it would let another site's page push.
func headerSecret(r *http.Request) (secret string, ok bool) {
	if secret, ok = strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		return secret, true
	}
	secret = basicSecret(r)
	return secret, secret != ""
}

// bearerKind says a credential of kind is a bearer token: an API token,
// a JWT-SVID, or an outside agent's wag token.
func bearerKind(kind string) bool { return kind == "token" || kind == "svid" || kind == "wag" }

// tokenCaller is the caller an API token (a job's too) or a JWT-SVID is
// for; nil for any other secret, a session's among them.
func (s *Server) tokenCaller(ctx context.Context, secret string) (*Principal, *Credential, error) {
	p, c, err := s.authenticate(ctx, secret)
	if err != nil || p == nil || !bearerKind(c.Kind) {
		return nil, nil, err
	}
	return p, c, nil
}

// callerTx runs f in a transaction as p (nil for no one) with cred, from
// r's address, and commits it when f has no error.
func (s *Server) callerTx(r *http.Request, p *Principal, cred *Credential, f func(ctx context.Context, qs *db.Queries) error) error {
	ctx := r.Context()
	caller := store.Caller{ClientIP: clientIP(r)}
	if p != nil {
		caller.PrincipalID = p.ID
		ctx = context.WithValue(ctx, principalKey, p)
	}
	if cred != nil {
		caller.CredentialID, caller.SessionProvider = cred.dbIDs()
		ctx = context.WithValue(ctx, credentialKey, cred)
	}
	tx, qs, err := s.store.Tx(ctx, caller, false)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	ctx = context.WithValue(ctx, txKey, &reqTx{tx: tx, q: qs})
	ctx = context.WithValue(ctx, stateKey, &requestState{sourceIP: sourceIP(r), userAgent: r.UserAgent()})
	if err := f(ctx, qs); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

const (
	unmetIP  = "Your address isn't on this organization's IP allowlist."
	unmetSSO = "The organization needs you to sign in with its single sign-on first."
)

// unmet says what keeps the caller from perm in a repo where they'd hold
// it otherwise: the org's IP allowlist or its single sign-on; "" when
// neither does.
func unmet(a db.AuthorizeRepoRow, perm string) string {
	switch {
	case a.Sso == "" || slices.Contains(a.Effective, perm) || !slices.Contains(a.Held, perm):
		return ""
	case a.Sso == "!ip":
		return unmetIP
	}
	return unmetSSO
}
