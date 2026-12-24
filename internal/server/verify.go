package server

import (
	"context"
	"log/slog"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/signing"
	"github.com/hyperspike/hagane/internal/store/db"
)

// forgeKeys are gitdb's signing keys as verification keys; none when
// gitdb can't list them (its commits then show unknown_key).
func (s *Server) forgeKeys(ctx context.Context) []signing.Key {
	fks, err := s.git.ForgeKeys(ctx)
	if err != nil {
		slog.WarnContext(ctx, "server: gitdb's signing keys", "err", err)
		return nil
	}
	var out []signing.Key
	for _, f := range fks {
		ks, err := f.Keys()
		if err != nil {
			slog.WarnContext(ctx, "server: a gitdb signing key", "err", err)
			continue
		}
		out = append(out, ks...)
	}
	return out
}

// commitKeys looks keys up in r's enterprise, for signing.Check.
func commitKeys(ctx context.Context, repo uuid.UUID) func(ids []string) ([]signing.Owned, error) {
	return func(ids []string) ([]signing.Owned, error) {
		rows, err := q(ctx).CommitKeysFor(ctx, db.CommitKeysForParams{Repo: repo, Ids: ids})
		if err != nil {
			return nil, err
		}
		out := make([]signing.Owned, len(rows))
		for i, r := range rows {
			out[i] = signing.Owned{Key: signing.Key{Kind: r.Kind, Fingerprint: r.Fingerprint, KeyIDs: ids, Public: r.PublicKey},
				Login: r.Login, Emails: r.Emails, Confirmed: r.Confirmed}
		}
		return out, nil
	}
}

// verifyCommits fills in the verification of cs's signed commits (the
// others are left without one). A failure to read signatures leaves
// them without one too, logged: the read still answers.
func (s *Server) verifyCommits(ctx context.Context, r *repoRow, cs []api.GitCommit) {
	var ids []string
	for _, c := range cs {
		if c.Signed {
			ids = append(ids, c.Id)
		}
	}
	if len(ids) == 0 {
		return
	}
	sigs, err := s.git.CommitSignatures(ctx, r.key(), ids)
	if err != nil {
		slog.WarnContext(ctx, "server: commit signatures", "repo", r.ID, "err", err)
		return
	}
	forge := s.forgeKeys(ctx)
	lookup := commitKeys(ctx, uuid.MustParse(r.ID))
	for i := range cs {
		sp, ok := sigs[cs[i].Id]
		if !cs[i].Signed || !ok {
			continue
		}
		res, err := signing.Check(sp.Signature, sp.Payload, forge, lookup, s.now())
		if err != nil {
			slog.WarnContext(ctx, "server: verifying a commit", "commit", cs[i].Id, "err", err)
			continue
		}
		v := api.CommitVerification{Verified: res.Verified, Reason: api.CommitVerificationReason(res.Reason),
			Signer: res.Signer, KeyFingerprint: res.Key}
		if res.Kind != "" {
			v.Kind = api.CommitVerificationKind(res.Kind)
		}
		cs[i].Verification = v
	}
}

// keysPart versions a commit read's ETag by the enterprise's signing keys,
// since its commits' verification changes with them.
func keysPart(ctx context.Context, r *repoRow) (string, error) {
	v, err := q(ctx).CommitKeysVersion(ctx, uuid.MustParse(r.ID))
	if err != nil {
		return "", internalError(err)
	}
	return "keys:" + v, nil
}

// signedCache keeps a commit read's caching, except that one with a signed
// commit is revalidated: the commits can't change, but their verification
// changes with the keys.
func signedCache(cache string, cs []api.GitCommit) string {
	for _, c := range cs {
		if c.Signed {
			return cacheRevalidate
		}
	}
	return cache
}
