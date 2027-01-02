package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/attest"
	"github.com/hyperspike/hagane/internal/attest/attestkey"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Signed attestations (00331, docs/design/attestations.md): provenance
// that Hagane writes from its own records for what jobs and agents push,
// and what jobs ask for (createAttestation), signed with Hagane's key and
// kept as Sigstore bundles, in Postgres and as referrers of the image.

const (
	ociManifest   = "application/vnd.oci.image.manifest.v1+json"
	ociEmpty      = "application/vnd.oci.empty.v1+json"
	maxPredicate  = 1 << 20
	attestTimeout = 10 * time.Second
	// AttestationKeysPath is where the public keys are published, for
	// cosign --key and admission controllers.
	AttestationKeysPath = "/.well-known/hagane/"
	attestSigningPEM    = AttestationKeysPath + "attestation.pub"
)

// registryHost is the host clients find images at.
func (s *Server) registryHost() string {
	host := s.baseURL
	if s.registry != nil && s.registry.URL != nil {
		host = s.registry.URL.String()
	}
	if u, err := url.Parse(host); err == nil {
		return u.Host
	}
	return ""
}

// attestPush is a push's pending provenance, in its transaction, when a
// job or an agent pushed it; 0 for none.
func (s *Server) attestPush(ctx context.Context, qs *db.Queries, repoID string, n packageName, digest string) (int64, error) {
	if s.attest == nil {
		return 0, nil
	}
	return qs.AttestPush(ctx, db.AttestPushParams{Repo: uuid.MustParse(repoID), Image: n.image, Digest: digest,
		Name: s.registryHost() + "/" + n.full, Now: s.now()})
}

// attestNow signs and stores attestation id, now that what made it has
// committed. A failure leaves it to the worker.
func (s *Server) attestNow(ctx context.Context, id int64) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), attestTimeout)
	defer cancel()
	rows, err := s.store.Queries().AttestClaim(ctx, db.AttestClaimParams{ID: id, Lim: 1, Now: s.now()})
	if err != nil {
		slog.WarnContext(ctx, "attestations: claiming one; the worker will", "id", id, "err", err)
		return
	}
	for _, r := range rows {
		if err := s.attestOne(ctx, r); err != nil {
			slog.WarnContext(ctx, "attestations: not signed or stored yet; the worker tries again", "id", id, "err", err)
		}
	}
}

// RunAttestations signs and stores pending attestations every so often,
// until ctx ends.
func (s *Server) RunAttestations(ctx context.Context, every time.Duration) {
	if s.attest == nil {
		return
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := s.Attestations(ctx); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "attestations", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Attestations signs and stores the pending attestations that are due,
// and signs the evidence versions that are (SignEvidence). One that fails
// is tried again later; the first error is returned.
func (s *Server) Attestations(ctx context.Context) error {
	first := s.pendingAttestations(ctx)
	if err := s.SignEvidence(ctx); err != nil && first == nil {
		first = err
	}
	return first
}

func (s *Server) pendingAttestations(ctx context.Context) error {
	var first error
	for {
		rows, err := s.store.Queries().AttestClaim(ctx, db.AttestClaimParams{Lim: 20, Now: s.now()})
		if err != nil {
			return err
		}
		for _, r := range rows {
			if err := s.attestOne(ctx, r); err != nil && first == nil {
				first = err
			}
		}
		if len(rows) < 20 {
			return first
		}
	}
}

// attestOne signs r if it isn't yet, and stores it as its subject's
// referrer if it's to be one.
func (s *Server) attestOne(ctx context.Context, r db.AttestClaimRow) (err error) {
	qs := s.store.Queries()
	bundle, keyID := r.Bundle, r.KeyID
	if r.SubjectGone {
		if bundle == nil {
			return qs.AttestDrop(ctx, r.ID)
		}
		return qs.AttestSigned(ctx, db.AttestSignedParams{ID: r.ID, Bundle: bundle, KeyID: keyID, Now: s.now()})
	}
	defer func() {
		if err == nil {
			return
		}
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), attestTimeout)
		defer cancel()
		var key *string
		if bundle != nil {
			key = &keyID
		}
		if ferr := qs.AttestFailed(fctx, db.AttestFailedParams{ID: r.ID, Error: err.Error(), Bundle: bundle, KeyID: key, Now: s.now()}); ferr != nil {
			err = errors.Join(err, ferr)
		}
	}()
	if bundle == nil {
		if bundle, keyID, err = s.signAttestation(ctx, r.Facts, r.Predicate, r.SubjectName, r.SubjectDigest, r.PredicateType); err != nil {
			return err
		}
	}
	ref := ""
	if r.ToRegistry {
		if s.registry == nil {
			return errors.New("attestations: there is no registry to store the referrer in")
		}
		if ref, err = s.storeReferrer(ctx, r.RepoID, r.Image, r.SubjectDigest, r.SubjectMediaType, r.SubjectSize, r.PredicateType, bundle); err != nil {
			return err
		}
	}
	return qs.AttestSigned(ctx, db.AttestSignedParams{ID: r.ID, Bundle: bundle, KeyID: keyID, Referrer: ref, Now: s.now()})
}

// signAttestation is the bundle of a statement about name at digest:
// predicate as given, or for provenance, written from facts.
func (s *Server) signAttestation(ctx context.Context, facts, predicate []byte, name, digest, predicateType string) ([]byte, string, error) {
	if s.attest == nil {
		return nil, "", attest.ErrNoKey
	}
	signer, err := s.attest.Signer(ctx)
	if err != nil {
		return nil, "", err
	}
	var pred any = json.RawMessage(predicate)
	if predicate == nil {
		f, err := attest.ParseFacts(facts)
		if err != nil {
			return nil, "", fmt.Errorf("attestations: the facts: %w", err)
		}
		pred = attest.NewProvenance(s.baseURL, f, name)
	}
	st, err := attest.NewStatement(name, digest, predicateType, pred)
	if err != nil {
		return nil, "", err
	}
	b, err := attest.Sign(ctx, signer, st)
	return b, signer.KeyID(), err
}

func sha256Digest(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// storeReferrer puts bundle in Storage as a referrer of subject, as
// cosign attaches one, and records it. It gives the referrer's digest, ""
// when the subject is gone.
func (s *Server) storeReferrer(ctx context.Context, repoID uuid.UUID, image, subject, subjectType string, subjectSize int64, predicateType string,
	bundle []byte) (string, error) {
	g := s.registry
	empty := []byte("{}")
	emptyD, bundleD := sha256Digest(empty), sha256Digest(bundle)
	m, err := json.Marshal(map[string]any{
		"schemaVersion": 2, "mediaType": ociManifest, "artifactType": attest.BundleMediaType,
		"config":  map[string]any{"mediaType": ociEmpty, "digest": emptyD, "size": len(empty), "data": base64.StdEncoding.EncodeToString(empty)},
		"layers":  []any{map[string]any{"mediaType": attest.BundleMediaType, "digest": bundleD, "size": len(bundle)}},
		"subject": map[string]any{"mediaType": subjectType, "digest": subject, "size": subjectSize},
		"annotations": map[string]string{"dev.sigstore.bundle.content": "dsse-envelope", "dev.sigstore.bundle.predicateType": predicateType,
			"org.opencontainers.image.created": s.now().UTC().Format(time.RFC3339)},
	})
	if err != nil {
		return "", err
	}
	digest := sha256Digest(m)
	qs := s.store.Queries()
	// Leased until recorded, as a push's are, so the collector (R4)
	// leaves the bytes.
	ids, err := qs.AttestLease(ctx, db.AttestLeaseParams{Digests: []string{emptyD, bundleD, digest}, Now: s.now()})
	if err != nil {
		return "", err
	}
	defer func() {
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), attestTimeout)
		defer cancel()
		if err := qs.PackageUnlease(uctx, db.PackageUnleaseParams{Ids: ids, Now: s.now()}); err != nil {
			slog.WarnContext(uctx, "attestations: dropping a lease; it lapses in a day", "err", err)
		}
	}()
	name := packageName{image: image}.storage(repoID.String())
	for _, b := range [][]byte{empty, bundle} {
		if err := g.putBlob(ctx, name, sha256Digest(b), b); err != nil {
			return "", err
		}
	}
	res, err := g.ask(ctx, http.MethodPut, storageAccess(name, actPush), "/manifests/m-"+strings.TrimPrefix(digest, "sha256:"), nil, ociManifest, m)
	if err != nil {
		return "", err
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("attestations: the storage registry answered the referrer with %s", res.Status)
	}
	notes, _ := json.Marshal(map[string]string{"dev.sigstore.bundle.content": "dsse-envelope", "dev.sigstore.bundle.predicateType": predicateType})
	ok, err := qs.AttestStore(ctx, db.AttestStoreParams{Repo: repoID, Image: image, Digest: digest, MediaType: ociManifest, ArtifactType: attest.BundleMediaType,
		Subject: subject, Size: int64(len(m)), Annotations: notes, Layers: []string{emptyD, bundleD}, Sizes: []int64{int64(len(empty)), int64(len(bundle))},
		Now: s.now()})
	if err != nil || !ok {
		return "", err
	}
	return digest, nil
}

// putBlob uploads body to Storage's name, unless it's there.
func (g *registry) putBlob(ctx context.Context, name, digest string, body []byte) error {
	acc := storageAccess(name, actPush)
	res, err := g.ask(ctx, http.MethodHead, acc, "/blobs/"+digest, nil, "", nil)
	if err != nil {
		return err
	}
	_ = res.Body.Close()
	if res.StatusCode == http.StatusOK {
		return nil
	}
	if res, err = g.ask(ctx, http.MethodPost, acc, "/blobs/uploads/", nil, "", nil); err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusAccepted {
		return fmt.Errorf("attestations: the storage registry answered an upload with %s", res.Status)
	}
	u, err := url.Parse(res.Header.Get("Location"))
	if err != nil {
		return err
	}
	rest, ok := strings.CutPrefix(u.Path, strings.TrimSuffix(g.Storage.Path, "/")+"/v2/"+name)
	if !ok {
		return fmt.Errorf("attestations: the storage registry's Location is elsewhere: %s", u.Path)
	}
	query := u.Query()
	query.Set("digest", digest)
	if res, err = g.ask(ctx, http.MethodPut, acc, rest, query, "application/octet-stream", body); err != nil {
		return err
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		return fmt.Errorf("attestations: the storage registry answered a blob with %s", res.Status)
	}
	return nil
}

// --- the API ---

func (s *Server) CreateAttestation(ctx context.Context, req api.CreateAttestationRequestObject) (api.CreateAttestationResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	b := req.Body
	if !ociDigest.MatchString(b.SubjectDigest) {
		return nil, invalid("subject_digest", "not a sha256 digest")
	}
	if b.SubjectName == "" || len(b.SubjectName) > 1024 || strings.ContainsRune(b.SubjectName, 0) {
		return nil, invalid("subject_name", "1 to 1024 characters")
	}
	pt := b.PredicateType
	var pred []byte
	if strings.HasPrefix(pt, "https://slsa.dev/provenance/") {
		if pt != attest.SLSAProvenance {
			return nil, invalid("predicate_type", "Hagane writes SLSA provenance v1 only: "+attest.SLSAProvenance)
		}
		if b.Predicate != nil {
			return nil, invalid("predicate", "Hagane writes provenance itself, from its records of the run; send none")
		}
	} else {
		if u, err := url.Parse(pt); err != nil || !u.IsAbs() || len(pt) > 512 {
			return nil, invalid("predicate_type", "an absolute URI, of at most 512 characters")
		}
		if b.Predicate == nil {
			return nil, invalid("predicate", "a predicate type that isn't provenance needs the job's predicate")
		}
		var err error
		if pred, err = json.Marshal(b.Predicate); err != nil {
			return nil, invalid("predicate", err.Error())
		}
		if len(pred) > maxPredicate || strings.Contains(string(pred), `\u0000`) {
			return nil, invalid("predicate", "at most 1 MiB, with no NUL")
		}
	}
	image := ""
	if b.PushToRegistry {
		image = b.Image
	}
	if s.attest == nil {
		return nil, problem(http.StatusServiceUnavailable, "unavailable", "This Hagane signs no attestations: it has no key.")
	}
	row, err := q(ctx).AttestRequest(ctx, db.AttestRequestParams{Repo: sc.rid, Name: b.SubjectName, Digest: b.SubjectDigest, PredicateType: pt,
		Predicate: pred, Image: image, ToRegistry: b.PushToRegistry, Now: s.now()})
	switch {
	case store.IsCode(err, "HGJOB"):
		return nil, problem(http.StatusForbidden, "job_only", "Only an Actions job attests, with its own token while it runs, in its own repository.")
	case store.IsCode(err, "42501"):
		return nil, problem(http.StatusForbidden, "forbidden", "The job needs attestations: write in its workflow's permissions:.")
	case store.IsCode(err, "HGNOV"):
		return nil, problem(http.StatusUnprocessableEntity, "no_version", "push_to_registry: the package has no version of that digest.")
	case err != nil:
		return nil, internalError(err)
	}
	bundle, keyID, err := s.signAttestation(ctx, row.Facts, pred, b.SubjectName, b.SubjectDigest, pt)
	if err != nil {
		slog.WarnContext(ctx, "attestations: a job's request not signed", "err", err)
		return nil, problem(http.StatusServiceUnavailable, "unavailable", "Hagane couldn't sign the attestation just now. Try again.")
	}
	if err := q(ctx).AttestRequestSigned(ctx, db.AttestRequestSignedParams{ID: row.ID, Bundle: bundle, KeyID: keyID, Now: s.now()}); err != nil {
		return nil, internalError(err)
	}
	if b.PushToRegistry {
		id := row.ID
		afterCommit(ctx, func() { s.attestNow(context.Background(), id) })
	}
	detail := map[string]any{"id": row.ID, "subject": b.SubjectDigest, "subject_name": b.SubjectName, "predicate_type": pt, "key_id": keyID}
	if f, err := attest.ParseFacts(row.Facts); err == nil && f.Run != nil {
		detail["run"], detail["workflow"], detail["job"] = f.Run.Number, f.Run.Workflow, f.Run.Job
	}
	if b.PushToRegistry {
		detail["package"] = map[string]any{"image": image}
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "repo:"+sc.repo.ID, detail
	rows, err := q(ctx).AttestList(ctx, db.AttestListParams{Repo: sc.rid, ID: row.ID, Lim: 1})
	if err != nil {
		return nil, internalError(err)
	}
	out, err := attestationsAPI(ctx, rows)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 { // a job that may attest but not read packages
		return nil, problem(http.StatusForbidden, "forbidden", "The job needs packages: read to see the attestation.")
	}
	return api.CreateAttestation201JSONResponse(out[0]), nil
}

func (s *Server) ListAttestations(ctx context.Context, req api.ListAttestationsRequestObject) (api.ListAttestationsResponseObject, error) {
	sc := s.issueScope(ctx)
	p := req.Params
	if p.SubjectDigest != "" && !ociDigest.MatchString(p.SubjectDigest) {
		return nil, invalid("subject_digest", "not a sha256 digest")
	}
	off, err := pageOf32(p.Cursor)
	if err != nil {
		return nil, err
	}
	lim := limitOr(p.Limit)
	arg := db.AttestListParams{Repo: sc.rid, Digest: p.SubjectDigest, Lim: int32(lim + 1), Off: off} // #nosec G115 -- lim is at most 100, the limit parameter's maximum
	if p.Image != "" {
		arg.Image = &p.Image
	}
	rows, err := q(ctx).AttestList(ctx, arg)
	if err != nil {
		return nil, internalError(err)
	}
	page := api.AttestationPage{}
	if len(rows) > lim {
		rows, page.NextCursor = rows[:lim], encodeCursor(strconv.Itoa(int(off)+lim))
	}
	if page.Items, err = attestationsAPI(ctx, rows); err != nil {
		return nil, err
	}
	return api.ListAttestations200JSONResponse(page), nil
}

// attestationsAPI is rows as the API has them, each verified against the
// keys published now.
func attestationsAPI(ctx context.Context, rows []db.AttestListRow) ([]api.Attestation, error) {
	out := []api.Attestation{}
	if len(rows) == 0 {
		return out, nil
	}
	keys, err := attestkey.Published(ctx, q(ctx))
	if err != nil {
		return nil, internalError(err)
	}
	byID := attest.ByID(keys)
	who := idSet{}
	for i := range rows {
		who.add(&rows[i].CreatedBy)
	}
	by, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	for _, r := range rows {
		a := api.Attestation{Id: r.ID, Image: r.Image, SubjectName: r.SubjectName, SubjectDigest: r.SubjectDigest, PredicateType: r.PredicateType,
			Source: api.AttestationSource(r.Source), State: api.AttestationState(r.State), KeyId: r.KeyID, Referrer: r.Referrer, Tries: int(r.Tries),
			Error: r.Error, CreatedAt: r.CreatedAt, CreatedBy: someone(by, r.CreatedBy)}
		if r.SignedAt.After(time.Unix(0, 0)) {
			a.SignedAt = r.SignedAt
		}
		if f, err := attest.ParseFacts(r.Facts); err == nil && f.Run != nil {
			a.Run = &api.PackageRun{Number: f.Run.Number, Workflow: f.Run.Workflow, CommitId: f.Run.SHA}
		}
		if r.Bundle != nil {
			if err := json.Unmarshal(r.Bundle, &a.Bundle); err != nil {
				return nil, internalError(err)
			}
			st, _, err := attest.Verify(r.Bundle, byID)
			a.Verified = err == nil && aboutDigest(st, r.SubjectDigest)
			if st == nil {
				st, _, _ = attest.Decode(r.Bundle)
			}
			if st != nil {
				raw, _ := json.Marshal(st)
				_ = json.Unmarshal(raw, &a.Statement)
			}
		}
		out = append(out, a)
	}
	return out, nil
}

// aboutDigest says st's subject is digest.
func aboutDigest(st *attest.Statement, digest string) bool {
	if st == nil || len(st.Subject) != 1 {
		return false
	}
	return "sha256:"+st.Subject[0].Digest["sha256"] == digest
}

func (s *Server) ListAttestationKeys(ctx context.Context, _ api.ListAttestationKeysRequestObject) (api.ListAttestationKeysResponseObject, error) {
	keys, err := attestkey.Published(ctx, q(ctx))
	if err != nil {
		return nil, internalError(err)
	}
	signing := ""
	if s.attest != nil {
		signing = s.attest.SigningID(ctx)
	}
	out := api.AttestationKeyList{Items: []api.AttestationKey{}, Url: strings.TrimSuffix(s.baseURL, "/") + attestSigningPEM}
	for _, k := range keys {
		out.Items = append(out.Items, api.AttestationKey{KeyId: k.ID, Pem: k.PEM(), Source: api.AttestationKeySource(k.Source),
			Signs: k.ID == signing, CreatedAt: k.CreatedAt, RetiredAt: k.RetiredAt})
	}
	return api.ListAttestationKeys200JSONResponse(out), nil
}

// AttestationKeys serves the public keys at AttestationKeysPath, for
// anyone: attestation.pub (the signing key), attestation-keys.pem (every
// published one) and attestation-keys/{key id}.pub.
func (s *Server) AttestationKeys() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		keys, err := attestkey.Published(r.Context(), s.store.Queries())
		if err != nil {
			slog.ErrorContext(r.Context(), "attestations: the published keys", "err", err)
			http.Error(w, "no keys just now", http.StatusServiceUnavailable)
			return
		}
		var body strings.Builder
		switch rest := strings.TrimPrefix(r.URL.Path, AttestationKeysPath); {
		case rest == "attestation.pub":
			id := ""
			if s.attest != nil {
				id = s.attest.SigningID(r.Context())
			}
			for _, k := range keys {
				if k.ID == id {
					body.WriteString(k.PEM())
				}
			}
		case rest == "attestation-keys.pem":
			for _, k := range keys {
				body.WriteString(k.PEM())
			}
		case strings.HasPrefix(rest, "attestation-keys/") && strings.HasSuffix(rest, ".pub"):
			id := strings.TrimSuffix(strings.TrimPrefix(rest, "attestation-keys/"), ".pub")
			for _, k := range keys {
				if k.ID == id {
					body.WriteString(k.PEM())
				}
			}
		}
		if body.Len() == 0 {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/x-pem-file")
		w.Header().Set("Cache-Control", "public, max-age=300")
		_, _ = io.WriteString(w, body.String())
	})
}
