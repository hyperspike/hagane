package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/cache"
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

// verificationKind is a signed commit's verification, by the repo, the
// commit, the enterprise's keys' version (keysPart) and gitdb's keys. A
// key's expiry or revocation date passes without a change to either, so
// a value is kept for ten minutes: a commit read's ETag doesn't see one
// either (signedCache).
var verificationKind = cache.JSON[api.CommitVerification]("verification", 1, 10*time.Minute)

// verifyCommits fills in the verification of cs's signed commits (the
// others are left without one). A failure to read signatures leaves
// them without one too, logged: the read still answers. keys is the
// read's keysPart. Verifications come from the results cache when they
// can, which spares reading the signatures, looking up their keys and
// checking them; one that fails isn't kept.
func (s *Server) verifyCommits(ctx context.Context, r *repoRow, cs []api.GitCommit, keys string) {
	var signed []int
	for i, c := range cs {
		if c.Signed {
			signed = append(signed, i)
		}
	}
	if len(signed) == 0 {
		return
	}
	forge := s.forgeKeys(ctx)
	h := sha256.New()
	for _, k := range forge {
		h.Write([]byte(k.Kind + ":" + k.Fingerprint + "\x00"))
	}
	forgeDigest := hex.EncodeToString(h.Sum(nil))[:16]
	cacheKeys := make([]string, len(signed))
	for j, i := range signed {
		cacheKeys[j] = r.ID + ":" + cs[i].Id + ":" + keys + ":" + forgeDigest
	}
	vs, err := cache.GetMany(ctx, s.results, verificationKind, cacheKeys, func(ctx context.Context, missing []int) ([]api.CommitVerification, []bool, error) {
		out := make([]api.CommitVerification, len(missing))
		keep := make([]bool, len(missing))
		ids := make([]string, len(missing))
		for j, m := range missing {
			ids[j] = cs[signed[m]].Id
		}
		sigs, err := s.git.CommitSignatures(ctx, r.key(), ids)
		if err != nil {
			slog.WarnContext(ctx, "server: commit signatures", "repo", r.ID, "err", err)
			return out, keep, nil
		}
		lookup := commitKeys(ctx, uuid.MustParse(r.ID))
		for j, id := range ids {
			sp, ok := sigs[id]
			if !ok {
				continue
			}
			res, err := signing.Check(sp.Signature, sp.Payload, forge, lookup, s.now())
			if err != nil {
				slog.WarnContext(ctx, "server: verifying a commit", "commit", id, "err", err)
				continue
			}
			v := api.CommitVerification{Verified: res.Verified, Reason: api.CommitVerificationReason(res.Reason),
				Signer: res.Signer, KeyFingerprint: res.Key}
			if res.Kind != "" {
				v.Kind = api.CommitVerificationKind(res.Kind)
			}
			out[j], keep[j] = v, true
		}
		return out, keep, nil
	})
	if err != nil {
		return
	}
	for j, i := range signed {
		cs[i].Verification = vs[j]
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
