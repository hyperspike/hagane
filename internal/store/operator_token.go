package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// OperatorLogin is the enterprise bot forge-operator acts as.
const OperatorLogin = "forge-operator"

// OperatorTokenLife is how long an operator token lives: a bot's longest.
const OperatorTokenLife = 30 * 24 * time.Hour

// OperatorTokenOverlap is how long the operator's older tokens keep
// working once a new one is minted, so the operator can switch to it.
const OperatorTokenOverlap = time.Hour

// MintOperatorToken makes the enterprise bot forge-operator in enterprise
// (once), makes it an owner of the enterprise, and mints it a token for
// OperatorTokenLife, which it returns; the token is stored only as a hash.
// The bot's earlier tokens expire within OperatorTokenOverlap. It runs as
// the schema owner (`hagane operator-token`), since nobody may yet hold a
// credential that could make an owner. Everything is audited.
//
// A bot, not a person, is the owner: the operator manages the
// enterprise's orgs, repos and bots as deployments declare them
// (forge-operator's docs/design/hagane-resources.md).
func MintOperatorToken(ctx context.Context, pool *pgxpool.Pool, enterprise string, at time.Time) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	secret := "hgbot_" + base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(secret))
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var eid string
		err := tx.QueryRow(ctx, `SELECT id FROM enterprises WHERE lower(slug) = lower($1)`, enterprise).Scan(&eid)
		if NotFound(err) {
			return fmt.Errorf("store: no enterprise %q", enterprise)
		}
		if err != nil {
			return err
		}
		var pid, kind string
		var org *string
		err = tx.QueryRow(ctx, `SELECT id, kind, org_id::text FROM principals
			WHERE enterprise_id = $1 AND lower(login) = lower($2) AND deleted_at IS NULL`, eid, OperatorLogin).Scan(&pid, &kind, &org)
		switch {
		case NotFound(err):
			if err := tx.QueryRow(ctx, `INSERT INTO principals (id, enterprise_id, login, kind, display_name, created_at, description)
				VALUES (gen_random_uuid(), $1, $2, 'bot', 'forge-operator', $3, 'Manages the orgs, repos and bots Kubernetes declares.')
				RETURNING id`, eid, OperatorLogin, at).Scan(&pid); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO audit_log (enterprise_id, at, event, operation, actor_kind, resource, detail)
				VALUES ($1, $2, 'bot.created', 'cli', 'operator', 'principal:' || $3, jsonb_build_object('login', $4::text, 'enterprise_bot', true))`,
				eid, at, pid, OperatorLogin); err != nil {
				return err
			}
		case err != nil:
			return err
		case kind != "bot" || org != nil:
			return fmt.Errorf("store: %q in enterprise %q isn't an enterprise bot", OperatorLogin, enterprise)
		}
		var added bool
		if err := tx.QueryRow(ctx, `WITH owner AS (
				SELECT id FROM roles WHERE enterprise_id IS NULL AND level = 'enterprise' AND name = 'owner'
			), prior AS (
				SELECT role_id FROM enterprise_members WHERE enterprise_id = $1 AND principal_id = $2
			), up AS (
				INSERT INTO enterprise_members (enterprise_id, principal_id, role_id) SELECT $1, $2, id FROM owner
				ON CONFLICT (enterprise_id, principal_id) DO UPDATE SET role_id = EXCLUDED.role_id
				RETURNING role_id
			)
			SELECT NOT EXISTS (SELECT 1 FROM prior JOIN owner ON owner.id = prior.role_id) FROM up`, eid, pid).Scan(&added); err != nil {
			return err
		}
		if added {
			if _, err := tx.Exec(ctx, `INSERT INTO audit_log (enterprise_id, at, event, operation, actor_kind, resource, detail)
				VALUES ($1, $2, 'enterprise.owner.added', 'cli', 'operator', 'principal:' || $3, jsonb_build_object('login', $4::text))`,
				eid, at, pid, OperatorLogin); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE credentials SET expires_at = least(expires_at, $2)
			WHERE principal_id = $1 AND kind = 'token' AND revoked_at IS NULL AND expires_at > $3`,
			pid, at.Add(OperatorTokenOverlap), at); err != nil {
			return err
		}
		var cid string
		if err := tx.QueryRow(ctx, `INSERT INTO credentials (principal_id, kind, secret_hash, created_at, expires_at, name)
			VALUES ($1, 'token', $2, $3, $4, 'forge-operator') RETURNING id`, pid, sum[:], at, at.Add(OperatorTokenLife)).Scan(&cid); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO audit_log (enterprise_id, at, event, operation, actor_kind, resource, detail)
			VALUES ($1, $2, 'bot.token.created', 'cli', 'operator', 'principal:' || $3,
				jsonb_build_object('login', $4::text, 'token_id', $5::text, 'expires_at', $6::timestamptz))`,
			eid, at, pid, OperatorLogin, cid, at.Add(OperatorTokenLife))
		return err
	})
	if err != nil {
		return "", err
	}
	return secret, nil
}
