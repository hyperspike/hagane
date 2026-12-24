package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/signing"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

func (s *Server) ListSigningKeys(ctx context.Context, _ api.ListSigningKeysRequestObject) (api.ListSigningKeysResponseObject, error) {
	rows, err := q(ctx).ListMyCommitKeys(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	emails, err := q(ctx).MyCommitEmails(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	if emails == nil {
		emails = []string{}
	}
	out := api.SigningKeyList{Items: make([]api.SigningKey, len(rows)), CommitEmails: emails}
	now := s.now()
	for i, r := range rows {
		out.Items[i] = signingKeyAPI(r.ID, r.Kind, r.Title, r.PublicKey, r.Fingerprint, r.Emails, r.CreatedAt, r.ConfirmedAt, now)
	}
	return api.ListSigningKeys200JSONResponse(out), nil
}

// signingKeyAPI is a stored key as the API gives it: an OpenPGP key with
// its key id, expiry, subkeys and state as of now.
func signingKeyAPI(id uuid.UUID, kind, title, public, fp string, emails []string, created time.Time, confirmed *time.Time,
	now time.Time) api.SigningKey {
	k := api.SigningKey{Id: id, Kind: api.SigningKeyKind(kind), Title: title, Fingerprint: fp, Emails: emails,
		State: api.SigningKeyValid, CreatedAt: created}
	if confirmed != nil {
		k.ConfirmedAt = *confirmed
	}
	if k.Emails == nil {
		k.Emails = []string{}
	}
	if kind != signing.GPG {
		return k
	}
	d, err := signing.DescribePGP(public, now)
	if err != nil {
		// ParseKey read it when it was added; a key that no longer reads
		// verifies nothing.
		k.State = api.SigningKeyCannotSign
		return k
	}
	k.KeyId, k.ExpiresAt, k.State = d.KeyID, d.Expires, api.SigningKeyState(d.State)
	k.Subkeys = make([]api.SigningSubkey, len(d.Subkeys))
	for i, sk := range d.Subkeys {
		k.Subkeys[i] = api.SigningSubkey{KeyId: sk.KeyID, CreatedAt: sk.Created, ExpiresAt: sk.Expires, CanSign: sk.CanSign,
			State: api.SigningSubkeyState(sk.State)}
	}
	return k
}

// A challenge lasts this long, and a user holds at most so many live ones.
const (
	keyChallengeTTL  = 10 * time.Minute
	keyChallengesMax = 20
)

func (s *Server) CreateSigningKeyChallenge(ctx context.Context, _ api.CreateSigningKeyChallengeRequestObject) (api.CreateSigningKeyChallengeResponseObject, error) {
	if p := principalFrom(ctx); p == nil || p.Kind != "user" {
		return nil, problem(http.StatusForbidden, "forbidden", "Only users have signing keys.")
	}
	now := s.now()
	if err := q(ctx).DropMyStaleKeyChallenges(ctx, now); err != nil {
		return nil, internalError(err)
	}
	n, err := q(ctx).CountMyLiveKeyChallenges(ctx, now)
	if err != nil {
		return nil, internalError(err)
	}
	if n >= keyChallengesMax {
		return nil, problem(http.StatusTooManyRequests, "too_many_challenges",
			"You have too many challenges waiting. Sign one of them, or wait ten minutes.")
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return nil, internalError(err)
	}
	token := "hagane-key-proof-" + base64.RawURLEncoding.EncodeToString(raw)
	exp := now.Add(keyChallengeTTL)
	switch err := q(ctx).CreateKeyChallenge(ctx, db.CreateKeyChallengeParams{Token: token, At: now, ExpiresAt: exp}); {
	case store.IsCode(err, "42501"):
		return nil, problem(http.StatusForbidden, "forbidden", "Only users have signing keys.")
	case err != nil:
		return nil, internalError(err)
	}
	stateFrom(ctx).resource = "user:" + principalFrom(ctx).ID
	return api.CreateSigningKeyChallenge201JSONResponse{Token: token, ExpiresAt: exp}, nil
}

// proveKey spends the caller's challenge and checks k's signature over it.
// The challenge is spent only when the request succeeds: a refusal rolls
// it back, so a wrong signature can be tried again.
func (s *Server) proveKey(ctx context.Context, k signing.Key, challenge, signature string) error {
	now := s.now()
	n, err := q(ctx).UseKeyChallenge(ctx, db.UseKeyChallengeParams{Token: strings.TrimSpace(challenge), At: &now})
	if err != nil {
		return internalError(err)
	}
	if n == 0 {
		return invalid("challenge", "Not a challenge of yours that is still open: they work once, for ten minutes. Get another.")
	}
	err = signing.VerifyProof(k, strings.TrimSpace(challenge), []byte(signature), now)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, signing.ErrNamespace):
		return invalid("signature", "That SSH signature is for another purpose. Sign in Hagane's namespace: ssh-keygen -Y sign -n hagane.")
	case errors.Is(err, signing.ErrKeyExpired):
		return invalid("signature", "The key has expired, so it can't sign. Extend its expiry, then sign again.")
	case errors.Is(err, signing.ErrKeyRevoked):
		return invalid("signature", "The key is revoked.")
	case errors.Is(err, signing.ErrUnsupported), errors.Is(err, signing.ErrMalformed):
		return invalid("signature", "Not an armored detached signature: SSH's (-----BEGIN SSH SIGNATURE-----) or OpenPGP's (-----BEGIN PGP SIGNATURE-----).")
	}
	return invalid("signature", "The signature doesn't check out: sign the challenge, exactly as given, with this key.")
}

func (s *Server) AddSigningKey(ctx context.Context, req api.AddSigningKeyRequestObject) (api.AddSigningKeyResponseObject, error) {
	if p := principalFrom(ctx); p == nil || p.Kind != "user" {
		return nil, problem(http.StatusForbidden, "forbidden", "Only users have signing keys.")
	}
	k, err := signing.ParseKey(req.Body.Key)
	if err != nil {
		return nil, invalid("key", strings.TrimPrefix(err.Error(), "signing: "))
	}
	if err := s.proveKey(ctx, k, req.Body.Challenge, req.Body.Signature); err != nil {
		return nil, err
	}
	title := ""
	if req.Body.Title != nil {
		title = strings.TrimSpace(*req.Body.Title)
	}
	if k.Emails == nil {
		k.Emails = []string{}
	}
	// Whoever added this key without proof loses it to the one who holds it.
	released, err := q(ctx).ReleaseUnconfirmedCommitKey(ctx, db.ReleaseUnconfirmedCommitKeyParams{Fingerprint: k.Fingerprint, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	r, err := q(ctx).AddCommitKey(ctx, db.AddCommitKeyParams{Kind: k.Kind, Title: title, PublicKey: k.Public,
		Fingerprint: k.Fingerprint, KeyIds: k.KeyIDs, Emails: k.Emails, At: s.now()})
	switch {
	case store.IsUniqueViolation(err, ""):
		return nil, problem(http.StatusConflict, "key_taken", "That key is already added, by you or someone else in your enterprise.")
	case store.IsCode(err, "42501"):
		return nil, problem(http.StatusForbidden, "forbidden", "Only users have signing keys.")
	case err != nil:
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "signing_key:" + r.ID.String()
	st.detail = map[string]any{"key_id": r.ID, "kind": r.Kind, "fingerprint": r.Fingerprint}
	if released != "" {
		st.detail["replaced_unconfirmed_key_id"] = released
	}
	return api.AddSigningKey201JSONResponse(signingKeyAPI(r.ID, r.Kind, r.Title, r.PublicKey, r.Fingerprint, r.Emails,
		r.CreatedAt, r.ConfirmedAt, s.now())), nil
}

func (s *Server) ConfirmSigningKey(ctx context.Context, req api.ConfirmSigningKeyRequestObject) (api.ConfirmSigningKeyResponseObject, error) {
	r, err := q(ctx).GetMyCommitKey(ctx, req.KeyId)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, notFound()
	case err != nil:
		return nil, internalError(err)
	}
	if r.ConfirmedAt != nil {
		return nil, problem(http.StatusConflict, "already_confirmed", "That key is confirmed already.")
	}
	k, err := signing.ParseKey(r.PublicKey)
	if err != nil {
		return nil, problem(http.StatusConflict, "unusable_key", "That key no longer reads as a key. Delete it.")
	}
	if err := s.proveKey(ctx, k, req.Body.Challenge, req.Body.Signature); err != nil {
		return nil, err
	}
	now := s.now()
	if _, err := q(ctx).ConfirmCommitKey(ctx, db.ConfirmCommitKeyParams{ID: r.ID, At: &now}); err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "signing_key:" + r.ID.String()
	st.detail = map[string]any{"key_id": r.ID, "kind": r.Kind, "fingerprint": r.Fingerprint}
	return api.ConfirmSigningKey200JSONResponse(signingKeyAPI(r.ID, r.Kind, r.Title, r.PublicKey, r.Fingerprint, r.Emails,
		r.CreatedAt, &now, now)), nil
}

func (s *Server) DeleteSigningKey(ctx context.Context, req api.DeleteSigningKeyRequestObject) (api.DeleteSigningKeyResponseObject, error) {
	n, err := q(ctx).RemoveCommitKey(ctx, db.RemoveCommitKeyParams{ID: req.KeyId, At: new(s.now())})
	if err != nil {
		return nil, internalError(err)
	}
	if n == 0 {
		return nil, notFound()
	}
	st := stateFrom(ctx)
	st.resource = "signing_key:" + req.KeyId.String()
	st.detail = map[string]any{"key_id": req.KeyId}
	return api.DeleteSigningKey204Response{}, nil
}
