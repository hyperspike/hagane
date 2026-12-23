package server

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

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
		out.Items[i] = signingKeyAPI(r.ID, r.Kind, r.Title, r.PublicKey, r.Fingerprint, r.Emails, r.CreatedAt, now)
	}
	return api.ListSigningKeys200JSONResponse(out), nil
}

// signingKeyAPI is a stored key as the API gives it: an OpenPGP key with
// its key id, expiry, subkeys and state as of now.
func signingKeyAPI(id uuid.UUID, kind, title, public, fp string, emails []string, created, now time.Time) api.SigningKey {
	k := api.SigningKey{Id: id, Kind: api.SigningKeyKind(kind), Title: title, Fingerprint: fp, Emails: emails,
		State: api.SigningKeyValid, CreatedAt: created}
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

func (s *Server) AddSigningKey(ctx context.Context, req api.AddSigningKeyRequestObject) (api.AddSigningKeyResponseObject, error) {
	if p := principalFrom(ctx); p == nil || p.Kind != "user" {
		return nil, problem(http.StatusForbidden, "forbidden", "Only users have signing keys.")
	}
	k, err := signing.ParseKey(req.Body.Key)
	if err != nil {
		return nil, invalid("key", strings.TrimPrefix(err.Error(), "signing: "))
	}
	title := ""
	if req.Body.Title != nil {
		title = strings.TrimSpace(*req.Body.Title)
	}
	if k.Emails == nil {
		k.Emails = []string{}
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
	return api.AddSigningKey201JSONResponse(signingKeyAPI(r.ID, r.Kind, r.Title, r.PublicKey, r.Fingerprint, r.Emails,
		r.CreatedAt, s.now())), nil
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
