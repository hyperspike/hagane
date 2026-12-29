package server

// Evidence, A3 (00652, docs/design/evidence.md decision 14): versions
// signed with the attestations key. A version written by a job, an agent
// task or an agent is signed always, a person's when they ask (sign on
// create, put or update). The write never waits on it: once it has
// committed the server signs it, and when that fails the attestations
// worker (RunAttestations) tries again. The signature is a Sigstore bundle
// whose DSSE envelope holds an in-toto statement: its subject is the
// body's SHA-256 (a link's, its URL's), its predicate what Hagane's
// records say of the version (attest.EvidencePredicate).

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/attest"
	"github.com/hyperspike/hagane/internal/attest/attestkey"
	"github.com/hyperspike/hagane/internal/store/db"
)

const evidenceSignBatch = 20

// signEvidenceNow signs version id, now that its write has committed. A
// failure is recorded, and left to the worker.
func (s *Server) signEvidenceNow(ctx context.Context, id uuid.UUID) {
	if s.attest == nil {
		return // no key: it waits, pending, as attestations do
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), attestTimeout)
	defer cancel()
	rows, err := s.store.Queries().EvidenceSignClaim(ctx, db.EvidenceSignClaimParams{ID: &id, Lim: 1, Now: s.now()})
	if err != nil {
		slog.WarnContext(ctx, "evidence: claiming a version to sign; the worker will", "version", id, "err", err)
		return
	}
	for _, r := range rows {
		if err := s.signEvidenceOne(ctx, r); err != nil {
			slog.WarnContext(ctx, "evidence: a version not signed yet; the worker tries again", "version", id, "err", err)
		}
	}
}

// SignEvidence signs the versions that are due, as the attestations
// worker does attestations. One that fails is tried again later; the first
// error is returned.
func (s *Server) SignEvidence(ctx context.Context) error {
	if s.attest == nil {
		return nil
	}
	var first error
	for {
		rows, err := s.store.Queries().EvidenceSignClaim(ctx, db.EvidenceSignClaimParams{Lim: evidenceSignBatch, Now: s.now()})
		if err != nil {
			return err
		}
		for _, r := range rows {
			if err := s.signEvidenceOne(ctx, r); err != nil && first == nil {
				first = err
			}
		}
		if len(rows) < evidenceSignBatch {
			return first
		}
	}
}

func (s *Server) signEvidenceOne(ctx context.Context, r db.EvidenceSignClaimRow) (err error) {
	qs := s.store.Queries()
	defer func() {
		if err == nil {
			return
		}
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), attestTimeout)
		defer cancel()
		if ferr := qs.EvidenceSignFailed(fctx, db.EvidenceSignFailedParams{ID: r.ID, Error: err.Error(), Now: s.now()}); ferr != nil {
			err = errors.Join(err, ferr)
		}
	}()
	bundle, keyID, err := s.signEvidenceVersion(ctx, r.Facts, r.Digest)
	if err != nil {
		return err
	}
	return qs.EvidenceSigned(ctx, db.EvidenceSignedParams{ID: r.ID, Bundle: bundle, KeyID: keyID, Now: s.now()})
}

// signEvidenceVersion is the bundle for a version whose content has
// digest, from facts (hagane_evidence_sign_claim's).
func (s *Server) signEvidenceVersion(ctx context.Context, facts []byte, digest string) ([]byte, string, error) {
	if s.attest == nil {
		return nil, "", attest.ErrNoKey
	}
	var p attest.EvidencePredicate
	if err := json.Unmarshal(facts, &p); err != nil {
		return nil, "", fmt.Errorf("evidence: the facts: %w", err)
	}
	p.Instance = strings.TrimSuffix(s.baseURL, "/")
	st, err := attest.NewEvidenceStatement(&p, digest)
	if err != nil {
		return nil, "", err
	}
	signer, err := s.attest.Signer(ctx)
	if err != nil {
		return nil, "", err
	}
	b, err := attest.Sign(ctx, signer, st)
	return b, signer.KeyID(), err
}

// evidenceKeys are the published keys, when any of vs is signed.
func evidenceKeys(ctx context.Context, vs []db.GetEvidenceVersionRow) (map[string]*ecdsa.PublicKey, error) {
	for _, v := range vs {
		if v.Signed {
			keys, err := attestkey.Published(ctx, q(ctx))
			if err != nil {
				return nil, internalError(err)
			}
			return attest.ByID(keys), nil
		}
	}
	return nil, nil
}

// evidenceVerified checks v's signature against keys, and that its
// statement is about this version of e as Hagane has it. It gives the key
// that signed it.
func evidenceVerified(on evidenceOn, e db.Evidence, v db.GetEvidenceVersionRow, keys map[string]*ecdsa.PublicKey) (string, bool) {
	st, by, err := attest.Verify(v.Signature, keys)
	if err != nil {
		_, hint, _ := attest.Decode(v.Signature)
		return hint, false
	}
	want := attest.EvidenceWant{RepoID: on.sc.rid.String(), Issue: on.i.Number, Artifact: int64(e.Number), Version: int64(v.Version),
		VersionID: v.ID.String(), Digest: "sha256:" + v.Sha256}
	if v.Body != "" { // read with its body: that too is what was signed
		want.Content = []byte(v.Body)
	}
	if v.Url != nil {
		want.Digest = attest.ContentDigest([]byte(*v.Url))
		want.Content = []byte(*v.Url)
	}
	if v.CommitSha != nil {
		want.Commit = *v.CommitSha
	}
	_, err = attest.CheckEvidence(st, want)
	return by, err == nil
}

// evidenceSignature is v's signature as the API has it.
func evidenceSignature(on evidenceOn, e db.Evidence, v db.GetEvidenceVersionRow, keys map[string]*ecdsa.PublicKey) api.IssueArtifactSignature {
	out := api.IssueArtifactSignature{State: api.SignatureUnsigned, Tries: int(v.SignTries)}
	switch {
	case v.Signed:
		out.State = api.SignatureSigned
		out.KeyId, out.Verified = evidenceVerified(on, e, v, keys)
		if v.SignedAt.After(time.Unix(0, 0)) {
			out.SignedAt = v.SignedAt
		}
	case v.SignPending && v.SignError != nil:
		out.State, out.Error = api.SignatureFailed, *v.SignError
	case v.SignPending:
		out.State = api.SignaturePending
	}
	return out
}

func notSigned(state api.IssueArtifactSignatureState) error {
	return problem(http.StatusNotFound, "not_signed", "The version isn't signed: it is "+string(state)+".")
}

// evidenceBundle is a version's signature as it was stored.
type evidenceBundle []byte

func (b evidenceBundle) visit(w http.ResponseWriter) error {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-cache")
	w.WriteHeader(http.StatusOK)
	_, err := w.Write(b)
	return err
}

func (b evidenceBundle) VisitGetIssueArtifactSignatureResponse(w http.ResponseWriter) error {
	return b.visit(w)
}
func (b evidenceBundle) VisitGetPullArtifactSignatureResponse(w http.ResponseWriter) error {
	return b.visit(w)
}

func (s *Server) evidenceSignatureOf(ctx context.Context, number int64, pullPath bool, ref string, version int) (evidenceBundle, error) {
	on, e, v, err := s.evidenceVersion(ctx, number, pullPath, ref, version)
	if err != nil {
		return nil, err
	}
	if !v.Signed {
		return nil, notSigned(evidenceSignature(on, e, v, nil).State)
	}
	return evidenceBundle(v.Signature), nil
}

func (s *Server) GetIssueArtifactSignature(ctx context.Context, req api.GetIssueArtifactSignatureRequestObject) (api.GetIssueArtifactSignatureResponseObject, error) {
	out, err := s.evidenceSignatureOf(ctx, req.Number, false, req.Artifact, req.Version)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Server) GetPullArtifactSignature(ctx context.Context, req api.GetPullArtifactSignatureRequestObject) (api.GetPullArtifactSignatureResponseObject, error) {
	out, err := s.evidenceSignatureOf(ctx, req.Number, true, req.Artifact, req.Version)
	if err != nil {
		return nil, err
	}
	return out, nil
}
