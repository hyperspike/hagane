// Package auth turns credentials into memory.Principal values. Personal
// access tokens are the first authenticator; upstream OIDC and the OAuth
// login flow are added in stages 03-04 behind the same interface.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// ErrInvalidCredential covers unknown, malformed, expired and revoked
// credentials alike, so callers cannot tell them apart.
var ErrInvalidCredential = errors.New("invalid credential")

// Authenticator verifies a bearer credential.
type Authenticator interface {
	Authenticate(ctx context.Context, credential string) (memory.Principal, time.Time, error)
}

const (
	// TokenPrefix marks Codeboard personal access tokens so secret scanners
	// can recognise them.
	TokenPrefix = "tmpat_"
	tokenBytes  = 32
	// DefaultTokenTTL is used when no expiry is requested.
	DefaultTokenTTL = 90 * 24 * time.Hour
	// MaxTokenTTL caps token lifetime.
	MaxTokenTTL = 366 * 24 * time.Hour
)

// PATs issues and verifies personal access tokens. Tokens are 256-bit random
// values shown once; only their SHA-256 hash is stored.
type PATs struct {
	pool *pgxpool.Pool
	now  func() time.Time
}

func NewPATs(pool *pgxpool.Pool) *PATs { return &PATs{pool: pool, now: time.Now} }

// WithClock returns a copy using now as the clock (for tests).
func (a *PATs) WithClock(now func() time.Time) *PATs { return &PATs{pool: a.pool, now: now} }

// IssuedToken is returned once at creation; Secret is never stored.
type IssuedToken struct {
	ID        uuid.UUID
	OrgID     uuid.UUID
	Secret    string
	ExpiresAt time.Time
}

func hashToken(secret string) []byte {
	h := sha256.Sum256([]byte(secret))
	return h[:]
}

// ErrOrgRequired means the principal belongs to several organizations, so
// a token must name the one it acts in.
var ErrOrgRequired = errors.New("the principal belongs to several organizations; choose one with --org")

// ErrNoOrg means the principal is an active member of no organization (or
// not of the one named), so no token can act anywhere.
var ErrNoOrg = errors.New("the principal is not an active member of that organization")

// Issue creates a token for a principal in its only organization. A
// principal in several organizations needs IssueFor.
func (a *PATs) Issue(ctx context.Context, principal uuid.UUID, name string, ttl time.Duration) (IssuedToken, error) {
	return a.IssueFor(ctx, principal, "", name, ttl)
}

// IssueFor creates a token for a principal that acts only in org (a root
// scope path or id). An empty org means the principal's only active
// organization (docs/decisions/portal-admin.md, "Credentials belong to one
// organization").
func (a *PATs) IssueFor(ctx context.Context, principal uuid.UUID, org, name string, ttl time.Duration) (IssuedToken, error) {
	var out IssuedToken
	err := postgres.WithTx(ctx, a.pool, uuid.Nil, func(tx postgres.Tx) error {
		orgID, err := ChooseOrg(ctx, tx.Q, principal, org)
		if err != nil {
			return err
		}
		out, err = IssueInTx(ctx, tx.Q, principal, orgID, name, ttl, a.now())
		return err
	})
	return out, err
}

// ChooseOrg resolves org (a root path or id, or empty for the only one)
// among the organizations principal is an active member of. Operator path.
func ChooseOrg(ctx context.Context, q *db.Queries, principal uuid.UUID, org string) (uuid.UUID, error) {
	orgs, err := q.ActiveOrgsOfPrincipal(ctx, principal)
	if err != nil {
		return uuid.Nil, err
	}
	if org == "" {
		switch len(orgs) {
		case 0:
			return uuid.Nil, ErrNoOrg
		case 1:
			return orgs[0].OrgID, nil
		}
		return uuid.Nil, ErrOrgRequired
	}
	for _, o := range orgs {
		if o.Path == org || o.OrgID.String() == org {
			return o.OrgID, nil
		}
	}
	return uuid.Nil, ErrNoOrg
}

// IssueInTx creates a token acting in org inside an existing transaction.
func IssueInTx(ctx context.Context, q *db.Queries, principal, org uuid.UUID, name string, ttl time.Duration, now time.Time) (IssuedToken, error) {
	if ttl <= 0 {
		ttl = DefaultTokenTTL
	}
	if ttl > MaxTokenTTL {
		return IssuedToken{}, fmt.Errorf("token lifetime exceeds %s", MaxTokenTTL)
	}
	raw := make([]byte, tokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return IssuedToken{}, err
	}
	secret := TokenPrefix + base64.RawURLEncoding.EncodeToString(raw)
	row, err := q.InsertPersonalAccessToken(ctx, db.InsertPersonalAccessTokenParams{
		PrincipalID: principal, OrgID: &org, Name: name, TokenPrefix: secret[:len(TokenPrefix)+4],
		TokenHash: hashToken(secret), ExpiresAt: now.Add(ttl),
	})
	if err != nil {
		return IssuedToken{}, err
	}
	return IssuedToken{ID: row.ID, OrgID: org, Secret: secret, ExpiresAt: row.ExpiresAt}, nil
}

// Revoke disables a token immediately.
func (a *PATs) Revoke(ctx context.Context, id uuid.UUID) error {
	return postgres.WithTx(ctx, a.pool, uuid.Nil, func(tx postgres.Tx) error {
		n, err := tx.Q.RevokePersonalAccessToken(ctx, id)
		if err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("token %s not found or already revoked", id)
		}
		return nil
	})
}

// Authenticate verifies a token and returns its principal and expiry.
func (a *PATs) Authenticate(ctx context.Context, credential string) (memory.Principal, time.Time, error) {
	if !strings.HasPrefix(credential, TokenPrefix) || len(credential) > 200 {
		return memory.Principal{}, time.Time{}, ErrInvalidCredential
	}
	var (
		p   memory.Principal
		exp time.Time
	)
	err := postgres.WithTx(ctx, a.pool, uuid.Nil, func(tx postgres.Tx) error {
		row, err := tx.Q.LookupPersonalAccessToken(ctx, hashToken(credential))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalidCredential
		}
		if err != nil {
			return err
		}
		if row.RevokedAt != nil || row.DisabledAt != nil || !a.now().Before(row.ExpiresAt) || row.OrgID == nil {
			return ErrInvalidCredential
		}
		// A token acts in its organization while its owner is an active
		// member there; a suspended or removed member's token stops working.
		// Membership is tenant data, read as the token's owner.
		if _, err := tx.Exec(ctx, "SELECT set_config('app.principal_id', $1, true)", row.PrincipalID.String()); err != nil {
			return err
		}
		status, err := tx.Q.OwnOrgMemberStatus(ctx, *row.OrgID)
		if err != nil {
			return err
		}
		if status != "active" {
			return ErrInvalidCredential
		}
		if err := tx.Q.TouchPersonalAccessToken(ctx, row.ID); err != nil {
			return err
		}
		p = memory.Principal{ID: row.PrincipalID, Kind: row.Kind, DisplayName: row.DisplayName, AuthMethod: "pat", OrgID: *row.OrgID, Attribution: memory.Attribution{AuthMethod: "pat", CredentialID: row.ID.String(), CredentialLabel: row.Name}}
		exp = row.ExpiresAt
		return nil
	})
	return p, exp, err
}

// ErrInsufficientScope means a valid credential lacks a required scope. The
// MCP adapter answers it with 403 and an insufficient_scope challenge.
var ErrInsufficientScope = errors.New("insufficient scope")

// Chain routes a credential to the PAT authenticator when it has the PAT
// prefix and to the OAuth access-token authenticator otherwise. OAuth may be
// nil (solo mode): then only PATs are accepted.
type Chain struct {
	PATs  Authenticator
	OAuth Authenticator
}

func (c Chain) Authenticate(ctx context.Context, credential string) (memory.Principal, time.Time, error) {
	if strings.HasPrefix(credential, TokenPrefix) || c.OAuth == nil {
		return c.PATs.Authenticate(ctx, credential)
	}
	return c.OAuth.Authenticate(ctx, credential)
}
