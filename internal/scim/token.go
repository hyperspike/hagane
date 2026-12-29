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
// owner's pool (hagane scim-token). holder is who it is for: "" for the
// IdP itself, or another caller, such as forge-operator. The same holder's
// earlier tokens for the provider expire after TokenOverlap; other
// holders' are untouched. The minting is audited.
func MintToken(ctx context.Context, owner *pgxpool.Pool, slug, holder string, now time.Time) (string, error) {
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
		if err := q.SCIMRetireTokens(ctx, db.SCIMRetireTokensParams{ProviderID: ip.ID, Until: now.Add(TokenOverlap), Holder: holder}); err != nil {
			return err
		}
		tid, err := q.SCIMInsertToken(ctx, db.SCIMInsertTokenParams{ProviderID: ip.ID, SecretHash: sum[:], At: now, Holder: holder})
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
			VALUES ($1, $2, 'scim.token.created', 'scim.token.created', 'hagane scim-token', 'cli', $3, jsonb_build_object('token_id', $4::text, 'holder', $5::text))`,
			ip.EnterpriseID, now, "idp:"+ip.ID.String(), tid.String(), holder)
		return err
	})
	if err != nil {
		return "", err
	}
	return secret, nil
}
