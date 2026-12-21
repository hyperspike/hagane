package scim

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/store/db"
)

// TokenOverlap is how long a provider's older tokens keep working once a
// new one is minted, so the IdP can be given the new one.
const TokenOverlap = 24 * time.Hour

// MintToken makes a SCIM token for the identity provider slug names and
// returns it; it is stored only as a hash. owner must be the schema
// owner's pool (hagane scim-token). The provider's earlier tokens expire
// after TokenOverlap. The minting is audited.
func MintToken(ctx context.Context, owner *pgxpool.Pool, slug string, now time.Time) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	secret := "hgscim_" + base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(secret))
	err := pgx.BeginFunc(ctx, owner, func(tx pgx.Tx) error {
		q := db.New(tx)
		ip, err := q.SCIMProvider(ctx, slug)
		if err != nil {
			return err
		}
		if err := q.SCIMRetireTokens(ctx, db.SCIMRetireTokensParams{ProviderID: ip.ID, Until: now.Add(TokenOverlap)}); err != nil {
			return err
		}
		tid, err := q.SCIMInsertToken(ctx, db.SCIMInsertTokenParams{ProviderID: ip.ID, SecretHash: sum[:], At: now})
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
			VALUES ($1, $2, 'scim.token.created', 'scim.token.created', 'hagane scim-token', 'cli', $3, jsonb_build_object('token_id', $4::text))`,
			ip.EnterpriseID, now, "idp:"+ip.ID.String(), tid.String())
		return err
	})
	if err != nil {
		return "", err
	}
	return secret, nil
}
