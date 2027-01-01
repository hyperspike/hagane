package server

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/signing"
)

// forgeKeysCache is the signing keys' caching: gitdb's are listed again
// every forgeKeysTTL (internal/gitdb), and a client's copy lasts a minute
// more, so a rotation reaches it within a few minutes.
const forgeKeysCache = "public, max-age=60"

// publishedKeys are the versions of gitdb's instance key, which sign what
// Hagane's writes make (signing.Published).
func (s *Server) publishedKeys(ctx context.Context) ([]signing.ForgeKey, error) {
	fks, err := s.git.ForgeKeys(ctx)
	if err != nil {
		slog.WarnContext(ctx, "server: gitdb's signing keys", "err", err)
		return nil, problem(http.StatusServiceUnavailable, "unavailable", "gitdb's signing keys can't be read; retry.")
	}
	return signing.Published(fks), nil
}

// GetSigningKeyGpg is GET /signing-key.gpg: gitdb's armored OpenPGP keys,
// for anyone, as Gitea's.
func (s *Server) GetSigningKeyGpg(ctx context.Context, _ api.GetSigningKeyGpgRequestObject) (api.GetSigningKeyGpgResponseObject, error) {
	fks, err := s.publishedKeys(ctx)
	if err != nil {
		return nil, err
	}
	b, err := signing.ArmoredKeys(fks)
	if err != nil {
		slog.WarnContext(ctx, "server: a gitdb OpenPGP key left out", "err", err)
	}
	if len(b) == 0 {
		return nil, problem(http.StatusNotFound, "not_found", "gitdb has no OpenPGP signing key to publish.")
	}
	return api.GetSigningKeyGpg200ApplicationpgpKeysResponse{Body: bytes.NewReader(b), ContentLength: int64(len(b)),
		Headers: api.GetSigningKeyGpg200ResponseHeaders{CacheControl: forgeKeysCache}}, nil
}

// GetSigningKeySsh is GET /signing-key.pub: gitdb's SSH public keys, for
// anyone.
func (s *Server) GetSigningKeySsh(ctx context.Context, _ api.GetSigningKeySshRequestObject) (api.GetSigningKeySshResponseObject, error) {
	fks, err := s.publishedKeys(ctx)
	if err != nil {
		return nil, err
	}
	keys := signing.AuthorizedKeys(fks)
	if keys == "" {
		return nil, problem(http.StatusNotFound, "not_found", "gitdb has no signing key to publish.")
	}
	return api.GetSigningKeySsh200TextResponse{Body: keys, Headers: api.GetSigningKeySsh200ResponseHeaders{CacheControl: forgeKeysCache}}, nil
}
