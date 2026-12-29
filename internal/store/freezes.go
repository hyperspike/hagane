package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Freezes from the CLI (hagane freezes, security-signals.md §5.2): an
// operator lists an enterprise's freezes and thaws one, as the schema
// owner, for when no owner can (the owners are frozen, or the IdP is
// down). A thaw is what an owner's unfreeze is, audited as
// security.unfrozen by the operator; gitdb and every Hagane hear of it
// through the tables' triggers.

// Freeze is one freeze.
type Freeze struct {
	// Org is the org's login for a freeze in one org, "" for the
	// enterprise's.
	Org         string     `json:"org,omitempty"`
	Login       string     `json:"login"`
	PrincipalID uuid.UUID  `json:"principal_id"`
	// What is frozen: principal, token, session, svid, wag or ssh_key.
	What         string     `json:"what"`
	CredentialID *uuid.UUID `json:"credential_id,omitempty"`
	FrozenAt     time.Time  `json:"frozen_at"`
	// FrozenBy is the person's login; "" for a finding's.
	FrozenBy  string     `json:"frozen_by,omitempty"`
	FindingID *uuid.UUID `json:"finding_id,omitempty"`
	Reason    string     `json:"reason,omitempty"`
}

// ErrNoEnterprise is an enterprise slug that names none.
var ErrNoEnterprise = errors.New("store: no such enterprise")

func enterpriseID(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, slug string) (uuid.UUID, error) {
	var eid uuid.UUID
	err := q.QueryRow(ctx, `SELECT id FROM enterprises WHERE lower(slug) = lower($1)`, slug).Scan(&eid)
	if NotFound(err) {
		return uuid.Nil, fmt.Errorf("%w: %s", ErrNoEnterprise, slug)
	}
	return eid, err
}

// ListFreezes is enterprise's freezes, the oldest first.
func ListFreezes(ctx context.Context, pool *pgxpool.Pool, enterprise string) ([]Freeze, error) {
	eid, err := enterpriseID(ctx, pool, enterprise)
	if err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx, `
SELECT '' AS org, p.login, p.id, 'principal' AS what, NULL::uuid AS cred, p.frozen_at, coalesce(b.login, ''), p.frozen_finding, p.frozen_reason
FROM principals p LEFT JOIN principals b ON b.id = p.frozen_by
WHERE p.enterprise_id = $1 AND p.frozen_at IS NOT NULL AND p.deleted_at IS NULL
UNION ALL
SELECT '', p.login, p.id, c.kind, c.id, c.frozen_at, coalesce(b.login, ''), c.frozen_finding, c.frozen_reason
FROM credentials c JOIN principals p ON p.id = c.principal_id LEFT JOIN principals b ON b.id = c.frozen_by
WHERE p.enterprise_id = $1 AND c.frozen_at IS NOT NULL AND c.revoked_at IS NULL AND p.deleted_at IS NULL
UNION ALL
SELECT '', p.login, p.id, 'ssh_key', k.id, k.frozen_at, coalesce(b.login, ''), k.frozen_finding, k.frozen_reason
FROM user_ssh_keys k JOIN principals p ON p.id = k.principal_id LEFT JOIN principals b ON b.id = k.frozen_by
WHERE p.enterprise_id = $1 AND k.frozen_at IS NOT NULL AND k.deleted_at IS NULL AND p.deleted_at IS NULL
UNION ALL
SELECT o.login, p.login, p.id, coalesce(c.kind, CASE WHEN f.credential_id IS NULL THEN 'principal' ELSE 'credential' END), f.credential_id,
  f.frozen_at, coalesce(b.login, ''), f.finding_id, f.reason
FROM org_freezes f JOIN orgs o ON o.id = f.org_id JOIN principals p ON p.id = f.principal_id
  LEFT JOIN credentials c ON c.id = f.credential_id LEFT JOIN principals b ON b.id = f.frozen_by
WHERE f.enterprise_id = $1
ORDER BY 6, 2`, eid)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Freeze, error) {
		var f Freeze
		err := r.Scan(&f.Org, &f.Login, &f.PrincipalID, &f.What, &f.CredentialID, &f.FrozenAt, &f.FrozenBy, &f.FindingID, &f.Reason)
		return f, err
	})
}

// Thaw is what to thaw: Login's principal (in the enterprise, and every
// org freeze of it), one of its credentials or SSH keys, or with Org, its
// freeze in that org.
type Thaw struct {
	Enterprise, Login string
	Credential        *uuid.UUID
	Org               string
	// State is the finding that froze it's, now: resolved (the default)
	// or dismissed.
	State string
	Note  string
}

// Thawed is what a thaw did.
type Thawed struct {
	Changed     bool // false: it wasn't frozen
	PrincipalID uuid.UUID
	FindingID   *uuid.UUID // the finding that froze it, now State
}

// ThawFreeze lifts a freeze, audited as the operator's.
func ThawFreeze(ctx context.Context, pool *pgxpool.Pool, t Thaw, at time.Time) (Thawed, error) {
	switch t.State {
	case "":
		t.State = "resolved"
	case "resolved", "dismissed":
	default:
		return Thawed{}, fmt.Errorf("store: a thawed freeze's finding is resolved or dismissed, not %q", t.State)
	}
	if len(t.Note) > 4096 {
		return Thawed{}, errors.New("store: a note is at most 4096 bytes")
	}
	var out Thawed
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		eid, err := enterpriseID(ctx, tx, t.Enterprise)
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `SELECT id FROM principals WHERE enterprise_id = $1 AND lower(login) = lower($2) AND deleted_at IS NULL`,
			eid, t.Login).Scan(&out.PrincipalID)
		if NotFound(err) {
			return fmt.Errorf("store: enterprise %q has no %q", t.Enterprise, t.Login)
		}
		if err != nil {
			return err
		}
		var finding *uuid.UUID
		var n int64
		switch {
		case t.Org != "":
			var oid uuid.UUID
			err := tx.QueryRow(ctx, `SELECT id FROM orgs WHERE enterprise_id = $1 AND lower(login) = lower($2) AND deleted_at IS NULL`,
				eid, t.Org).Scan(&oid)
			if NotFound(err) {
				return fmt.Errorf("store: enterprise %q has no org %q", t.Enterprise, t.Org)
			}
			if err != nil {
				return err
			}
			rows, err := tx.Query(ctx, `DELETE FROM org_freezes WHERE org_id = $1 AND principal_id = $2 AND credential_id IS NOT DISTINCT FROM $3
				RETURNING finding_id`, oid, out.PrincipalID, t.Credential)
			if err != nil {
				return err
			}
			ids, err := pgx.CollectRows(rows, pgx.RowTo[*uuid.UUID])
			if err != nil {
				return err
			}
			if n = int64(len(ids)); n > 0 {
				finding = ids[0]
			}
		case t.Credential != nil:
			// A token or session, else an SSH key, of the principal's.
			for _, table := range []string{"credentials", "user_ssh_keys"} {
				gone := "revoked_at"
				if table == "user_ssh_keys" {
					gone = "deleted_at"
				}
				err := tx.QueryRow(ctx, `SELECT frozen_finding FROM `+table+` WHERE id = $1 AND principal_id = $2 AND `+gone+` IS NULL
					AND frozen_at IS NOT NULL FOR UPDATE`, *t.Credential, out.PrincipalID).Scan(&finding)
				if NotFound(err) {
					continue
				}
				if err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `UPDATE `+table+` SET frozen_at = NULL, frozen_by = NULL, frozen_reason = '', frozen_finding = NULL
					WHERE id = $1`, *t.Credential); err != nil {
					return err
				}
				n = 1
				break
			}
			if n == 0 {
				var exists bool
				if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM credentials WHERE id = $1 AND principal_id = $2)
					OR EXISTS (SELECT 1 FROM user_ssh_keys WHERE id = $1 AND principal_id = $2)`, *t.Credential, out.PrincipalID).Scan(&exists); err != nil {
					return err
				}
				if !exists {
					return fmt.Errorf("store: %s has no credential %s", t.Login, *t.Credential)
				}
			}
		default:
			err := tx.QueryRow(ctx, `SELECT frozen_finding FROM principals WHERE id = $1 AND frozen_at IS NOT NULL FOR UPDATE`,
				out.PrincipalID).Scan(&finding)
			switch {
			case NotFound(err):
			case err != nil:
				return err
			default:
				if _, err := tx.Exec(ctx, `UPDATE principals SET frozen_at = NULL, frozen_by = NULL, frozen_reason = '', frozen_finding = NULL
					WHERE id = $1`, out.PrincipalID); err != nil {
					return err
				}
				n = 1
			}
			// As an owner's: the principal's org freezes go too.
			tag, err := tx.Exec(ctx, `DELETE FROM org_freezes WHERE principal_id = $1 AND credential_id IS NULL`, out.PrincipalID)
			if err != nil {
				return err
			}
			n += tag.RowsAffected()
		}
		if n == 0 {
			return nil
		}
		out.Changed = true
		if finding != nil {
			tag, err := tx.Exec(ctx, `UPDATE security_findings SET state = $2, decided_by = NULL, decided_at = $3,
				note = CASE WHEN $4::text = '' THEN note ELSE $4::text END
				WHERE id = $1 AND state IN ('open', 'confirmed')`, *finding, t.State, at, t.Note)
			if err != nil {
				return err
			}
			if tag.RowsAffected() > 0 {
				out.FindingID = finding
			}
		}
		detail := map[string]any{"login": t.Login, "by": "cli"}
		if t.Credential != nil {
			detail["credential_id"] = t.Credential.String()
		}
		if t.Org != "" {
			detail["org"] = t.Org
		}
		if t.Note != "" {
			detail["note"] = t.Note
		}
		if out.FindingID != nil {
			detail["finding_id"], detail["finding_state"] = out.FindingID.String(), t.State
		}
		_, err = tx.Exec(ctx, `INSERT INTO audit_log (enterprise_id, at, event, operation, actor_kind, resource, detail)
			VALUES ($1, $2, 'security.unfrozen', 'cli', 'operator', 'principal:' || $3::text, $4)`, eid, at, out.PrincipalID, detail)
		return err
	})
	return out, err
}
