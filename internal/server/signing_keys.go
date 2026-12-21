package server

import (
	"context"
	"net/http"
	"strings"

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
	out := api.SigningKeyList{Items: make([]api.SigningKey, len(rows))}
	for i, r := range rows {
		out.Items[i] = api.SigningKey{Id: r.ID, Kind: api.SigningKeyKind(r.Kind), Title: r.Title, Fingerprint: r.Fingerprint,
			Emails: r.Emails, CreatedAt: r.CreatedAt}
	}
	return api.ListSigningKeys200JSONResponse(out), nil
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
	return api.AddSigningKey201JSONResponse(api.SigningKey{Id: r.ID, Kind: api.SigningKeyKind(r.Kind), Title: r.Title,
		Fingerprint: r.Fingerprint, Emails: r.Emails, CreatedAt: r.CreatedAt}), nil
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
