// Package localaccount is what local accounts' invitations need on both
// sides of Hagane (docs/design/local-accounts.md): the API's owners and
// the operator's CLI make them, sign-in (internal/login) takes them.
//
// An invitation is a one-time token, valid InvitationTTL, kept only as its
// hash (00628 local_invitations). Its link is the sign-in page with the
// token in the fragment, so that it reaches no server's log and no
// Referer.
package localaccount

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// InvitationTTL is how long an invitation may be used.
const InvitationTTL = 7 * 24 * time.Hour

// Break-glass owners (local-accounts.md §4): in an enterprise with an
// identity provider, at most MaxBreakGlassOwners local accounts are
// owners, and their sessions last BreakGlassSession at most. 00630 keeps
// to both; these are for what is said.
const (
	MaxBreakGlassOwners = 3
	BreakGlassSession   = 8 * time.Hour
)

// NewToken is a fresh invitation token and its hash, what is kept.
func NewToken() (token string, hash []byte) {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	token = base64.RawURLEncoding.EncodeToString(b)
	return token, Hash(token)
}

// Hash is how a token is kept (as other credentials are).
func Hash(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// Link is the page that enrols with token at provider (its slug).
func Link(baseURL, provider, token string) string {
	return strings.TrimRight(baseURL, "/") + "/login?" + url.Values{"provider": {provider}}.Encode() + "#invitation=" + token
}

// Refusal says why an invitation wasn't made, for an outcome of
// hagane_local_invite_make other than invited; "" for one it doesn't know.
func Refusal(outcome, login string) string {
	switch outcome {
	case "off":
		return "Local accounts are off in this enterprise: turn them on first."
	case "owners_only":
		return "Local accounts are for the enterprise's owners only in this enterprise, and " + login + " isn't one."
	case "invalid_login":
		return "That can't be a login: letters, digits, '.', '_' and '-', starting with a letter or digit."
	case "taken":
		return "The name " + login + " is taken by a user, bot, agent or org."
	case "unknown":
		return "The enterprise has no local account " + login + "."
	case "owner_cap":
		return fmt.Sprintf("The enterprise has an identity provider, so its owners' local accounts are break-glass, and it has %d "+
			"already (open invitations counted), the most it may have.", MaxBreakGlassOwners)
	}
	return ""
}

// Invitation is one made: its link is shown once.
type Invitation struct {
	Login, Provider, Email, URL string
	Owner, Reset                bool
	ExpiresAt                   time.Time
}

// Invite makes an invitation as the schema owner, for the operator's
// `hagane local-account invite` (owner: enrolling makes them an owner of
// the enterprise) and `hagane local-account reset` (reset). It is
// audited as the operator's.
func Invite(ctx context.Context, pool *pgxpool.Pool, baseURL, enterprise, login string, owner, reset bool, at time.Time) (Invitation, error) {
	var inv Invitation
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var eid uuid.UUID
		err := tx.QueryRow(ctx, `SELECT id FROM enterprises WHERE lower(slug) = lower($1)`, enterprise).Scan(&eid)
		if err == pgx.ErrNoRows {
			return fmt.Errorf("localaccount: no enterprise %q", enterprise)
		}
		if err != nil {
			return err
		}
		token, hash := NewToken()
		var outcome string
		var pid uuid.UUID
		err = tx.QueryRow(ctx, `SELECT outcome, coalesce(principal_id, '00000000-0000-0000-0000-000000000000'),
			coalesce(login, ''), coalesce(provider_slug, ''), coalesce(email, ''), coalesce(is_owner, false),
			coalesce(expires_at, 'epoch')
			FROM hagane_local_invite_make($1, $2, '', '', $3, $4, $5, NULL, $6, $7)`,
			eid, login, owner, reset, hash, InvitationTTL, at).
			Scan(&outcome, &pid, &inv.Login, &inv.Provider, &inv.Email, &inv.Owner, &inv.ExpiresAt)
		if err != nil {
			return err
		}
		if outcome != "invited" {
			if msg := Refusal(outcome, login); msg != "" {
				return fmt.Errorf("localaccount: %s", msg)
			}
			return fmt.Errorf("localaccount: %s", outcome)
		}
		inv.Reset, inv.URL = reset, Link(baseURL, inv.Provider, token)
		event := "localaccount.invited"
		if reset {
			event = "localaccount.reset"
		}
		_, err = tx.Exec(ctx, `INSERT INTO audit_log (enterprise_id, at, event, operation, actor_kind, resource, detail)
			VALUES ($1, $2, $3, 'cli', 'operator', 'principal:' || $4, jsonb_build_object('login', $5::text, 'owner', $6::boolean,
			  'expires_at', $7::timestamptz))`, eid, at, event, pid, inv.Login, inv.Owner, inv.ExpiresAt)
		return err
	})
	return inv, err
}

// InactiveAfter is how long unused makes a local account inactive: its
// enterprise's owners are told of it (docs/design/local-accounts.md §7).
const InactiveAfter = 90 * 24 * time.Hour
