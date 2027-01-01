package server_test

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
)

// Evidence, A3 (docs/design/evidence.md decision 14): signed versions.
// Bundles are checked as an outside verifier would, with the key from its
// well-known URL and DSSE's PAE rebuilt by hand (verifyDSSE).

// newSignedHarness is newHarness with an attestations key sealed by seal,
// and the published keys at their well-known paths.
func newSignedHarness(t *testing.T, seal secrets.Sealer) *harness {
	t.Helper()
	s := servertest.NewWithAttest(t, seal)
	mux := http.NewServeMux()
	mux.Handle(server.AttestationKeysPath, s.Server.AttestationKeys())
	mux.Handle("/", checkPerms(t, s.DB, newConformance(t).wrap(server.New(s.Server))))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return &harness{t: t, srv: s, ts: ts}
}

func (h *harness) signingKeyPEM() []byte {
	h.t.Helper()
	res, err := http.Get(h.ts.URL + "/.well-known/hagane/attestation.pub")
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != 200 {
		h.t.Fatalf("the signing key: %d %v", res.StatusCode, err)
	}
	return b
}

func parsePEMKey(t *testing.T, b []byte) *ecdsa.PublicKey {
	t.Helper()
	blk, _ := pem.Decode(b)
	if blk == nil || blk.Type != "PUBLIC KEY" {
		t.Fatalf("not a public key: %s", b)
	}
	k, err := x509.ParsePKIXPublicKey(blk.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	ec, ok := k.(*ecdsa.PublicKey)
	if !ok {
		t.Fatalf("%T", k)
	}
	return ec
}

// issueVersion is version v of name on issue n, as bob reads it.
func issueVersion(t *testing.T, c *client.ClientWithResponses, n int64, name string, v int) client.IssueArtifactVersion {
	t.Helper()
	r, err := c.GetIssueArtifactVersionWithResponse(ctx, "acme", "widgets", n, name, v, nil)
	want(t, name+" v"+itoa(int64(v)), r, err, 200)
	return *r.JSON200
}

// issueBundle is version v's signature, as served.
func issueBundle(t *testing.T, c *client.ClientWithResponses, n int64, name string, v int) []byte {
	t.Helper()
	r, err := c.GetIssueArtifactSignatureWithResponse(ctx, "acme", "widgets", n, name, v)
	want(t, name+" v"+itoa(int64(v))+"'s signature", r, err, 200)
	return r.Body
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// TestEvidenceSigned: a person's version is signed when asked, and not
// otherwise; an agent's and a job's always are. The statement is checked
// by hand: its subject is the body's SHA-256 (a link's, its URL's), its
// predicate Hagane's records. A restore of a signed version is signed. A
// forged statement, a changed body, and a revoked key verify no longer.
func TestEvidenceSigned(t *testing.T) {
	t.Parallel()
	h := newSignedHarness(t, secrets.RandomKey())
	bob, agent := h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob)
	pub := parsePEMKey(t, h.signingKeyPEM())
	n := openIssue(t, bob, "widgets", "Signed").Number

	// Unsigned unless asked.
	putArtifact(t, bob, n, "Report", client.PutIssueArtifact{Body: ptr("first")}, 201)
	if v := issueVersion(t, bob, n, "Report", 1); v.Signature.State != client.SignatureUnsigned || v.Signature.Verified {
		t.Fatalf("v1: %+v", v.Signature)
	}
	nope, err := bob.GetIssueArtifactSignatureWithResponse(ctx, "acme", "widgets", n, "Report", 1)
	want(t, "an unsigned version's signature", nope, err, 404)

	const body = "# Security review\n\nNothing found.\n"
	putArtifact(t, bob, n, "Report", client.PutIssueArtifact{Body: ptr(body), Sign: ptr(true)}, 200)
	v2 := issueVersion(t, bob, n, "Report", 2)
	if v2.Signature.State != client.SignatureSigned || !v2.Signature.Verified || v2.Signature.KeyId == nil || v2.Signature.SignedAt == nil {
		t.Fatalf("v2: %+v", v2.Signature)
	}
	b := issueBundle(t, bob, n, "Report", 2)
	st, ok := verifyDSSE(t, b, pub)
	if !ok {
		t.Fatal("v2's bundle doesn't verify with the published key")
	}
	var e struct{ ID string }
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT id::text FROM evidence WHERE name = 'Report'`).Scan(&e.ID); err != nil {
		t.Fatal(err)
	}
	for what, got := range map[string][2]any{
		"type":           {jsonAt(st, "_type"), "https://in-toto.io/Statement/v1"},
		"predicate type": {jsonAt(st, "predicateType"), "https://hagane.dev/evidence/v1"},
		"subject":        {jsonAt(st, "subject", 0, "name"), "acme/widgets/issues/" + itoa(n) + "/artifacts/1/versions/2"},
		"digest":         {jsonAt(st, "subject", 0, "digest", "sha256"), sha256Hex(body)},
		"instance":       {jsonAt(st, "predicate", "instance"), servertest.BaseURL},
		"owner":          {jsonAt(st, "predicate", "repository", "owner"), "acme"},
		"repo":           {jsonAt(st, "predicate", "repository", "name"), "widgets"},
		"issue":          {jsonAt(st, "predicate", "issue", "number"), float64(n)},
		"kind":           {jsonAt(st, "predicate", "issue", "kind"), "issue"},
		"artifact":       {jsonAt(st, "predicate", "artifact", "id"), e.ID},
		"name":           {jsonAt(st, "predicate", "artifact", "name"), "Report"},
		"number":         {jsonAt(st, "predicate", "artifact", "number"), float64(1)},
		"version":        {jsonAt(st, "predicate", "version", "number"), float64(2)},
		"size":           {jsonAt(st, "predicate", "version", "size"), float64(len(body))},
		"writer":         {jsonAt(st, "predicate", "writer", "login"), "bob"},
		"writer kind":    {jsonAt(st, "predicate", "writer", "kind"), "user"},
		"by agent":       {jsonAt(st, "predicate", "by_agent"), false},
		"no run":         {jsonAt(st, "predicate", "run"), nil},
		"no commit":      {jsonAt(st, "predicate", "commit"), nil},
	} {
		if got[0] != got[1] {
			t.Errorf("%s: %v, not %v", what, got[0], got[1])
		}
	}

	// cosign, as anyone outside would check it: the body as the blob.
	if cosign, err := exec.LookPath("cosign"); err != nil {
		t.Log("cosign isn't on PATH: verify-blob-attestation not run")
	} else {
		dir := t.TempDir()
		for f, b := range map[string][]byte{"hagane.pub": h.signingKeyPEM(), "bundle.json": b, "body.md": []byte(body), "other.md": []byte("other")} {
			if err := os.WriteFile(filepath.Join(dir, f), b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		offline := cosignOffline(t, cosign, "verify-blob-attestation")
		args := func(blob string) []string {
			return append(append([]string{"verify-blob-attestation", "--key", filepath.Join(dir, "hagane.pub"), "--bundle", filepath.Join(dir, "bundle.json"),
				"--type", "https://hagane.dev/evidence/v1"}, offline...), filepath.Join(dir, blob))
		}
		if out, err := exec.CommandContext(ctx, cosign, args("body.md")...).CombinedOutput(); err != nil {
			t.Errorf("cosign verify-blob-attestation: %v\n%s", err, out)
		} else {
			t.Logf("cosign verify-blob-attestation passed:\n%s", out)
		}
		if out, err := exec.CommandContext(ctx, cosign, args("other.md")...).CombinedOutput(); err == nil {
			t.Errorf("cosign verified another body:\n%s", out)
		}
	}

	// A link's subject is its URL's SHA-256.
	const link = "https://grafana.example.com/d/1"
	putArtifact(t, bob, n, "Dashboard", client.PutIssueArtifact{Url: ptr(link), Type: ptr(client.ArtifactLink), Sign: ptr(true)}, 201)
	lst, ok := verifyDSSE(t, issueBundle(t, bob, n, "Dashboard", 1), pub)
	if !ok || jsonAt(lst, "subject", 0, "digest", "sha256") != sha256Hex(link) || jsonAt(lst, "predicate", "version", "url") != link {
		t.Fatalf("the link's statement: %v %v", ok, lst)
	}

	// An agent's is signed unasked, naming it.
	putArtifact(t, agent, n, "Agent notes", client.PutIssueArtifact{Body: ptr("from the agent")}, 201)
	av := issueVersion(t, bob, n, "Agent notes", 1)
	ast, ok := verifyDSSE(t, issueBundle(t, bob, n, "Agent notes", 1), pub)
	if av.Signature.State != client.SignatureSigned || !ok || jsonAt(ast, "predicate", "writer", "kind") != "agent" ||
		jsonAt(ast, "predicate", "by_agent") != true {
		t.Fatalf("the agent's: %+v %v", av.Signature, ast)
	}

	// Restoring v2 signs v3; restoring v1 doesn't sign v4.
	rs, err := bob.RestoreIssueArtifactVersionWithResponse(ctx, "acme", "widgets", n, "Report", 2)
	want(t, "restore v2", rs, err, 201)
	if v := issueVersion(t, bob, n, "Report", 3); v.Signature.State != client.SignatureSigned || !v.Signature.Verified {
		t.Fatalf("v3: %+v", v.Signature)
	}
	rs, err = bob.RestoreIssueArtifactVersionWithResponse(ctx, "acme", "widgets", n, "Report", 1)
	want(t, "restore v1", rs, err, 201)
	if v := issueVersion(t, bob, n, "Report", 4); v.Signature.State != client.SignatureUnsigned {
		t.Fatalf("v4: %+v", v.Signature)
	}

	// Tampering. v2's statement claims another body, under its signature.
	var bundle map[string]any
	if err := json.Unmarshal(b, &bundle); err != nil {
		t.Fatal(err)
	}
	payload, _ := base64.StdEncoding.DecodeString(jsonAt(bundle, "dsseEnvelope", "payload").(string))
	forged := strings.Replace(string(payload), sha256Hex(body), sha256Hex("forged"), 1)
	bundle["dsseEnvelope"].(map[string]any)["payload"] = base64.StdEncoding.EncodeToString([]byte(forged))
	fb, _ := json.Marshal(bundle)
	if _, ok := verifyDSSE(t, fb, pub); ok {
		t.Fatal("a forged statement verifies by hand")
	}
	h.super(`UPDATE evidence_versions v SET signature = $1 FROM evidence e WHERE e.id = v.artifact_id AND e.name = 'Report' AND v.version = 2`, fb)
	if v := issueVersion(t, bob, n, "Report", 2); v.Signature.State != client.SignatureSigned || v.Signature.Verified {
		t.Fatalf("a forged statement: %+v", v.Signature)
	}
	// v3's body changed in the store, behind Hagane's back.
	h.super(`UPDATE evidence_bodies SET content = 'tampered' WHERE content = $1`, body)
	if v := issueVersion(t, bob, n, "Report", 3); v.Signature.Verified {
		t.Fatalf("a changed body: %+v", v.Signature)
	}
	// v3's signature moved to v4: it is about another version.
	h.super(`UPDATE evidence_versions v SET signature = (SELECT signature FROM evidence_versions w WHERE w.artifact_id = v.artifact_id AND w.version = 3)
		FROM evidence e WHERE e.id = v.artifact_id AND e.name = 'Report' AND v.version = 4`)
	if v := issueVersion(t, bob, n, "Report", 4); v.Signature.State != client.SignatureSigned || v.Signature.Verified {
		t.Fatalf("a moved signature: %+v", v.Signature)
	}
	// The key revoked: nothing it signed is verified here.
	if _, err := h.srv.Attest.Revoke(ctx, *v2.Signature.KeyId); err != nil {
		t.Fatal(err)
	}
	if v := issueVersion(t, bob, n, "Agent notes", 1); v.Signature.Verified {
		t.Fatalf("after revocation: %+v", v.Signature)
	}
	var signed int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event = 'evidence.signed' AND actor_kind = 'system'`).Scan(&signed); err != nil || signed != 4 {
		t.Fatalf("evidence.signed audited %d times: %v", signed, err)
	}
}

// TestPullEvidenceSigned: a job's version, on the pulls path, is signed
// unasked: the predicate names its run and job, the pull request and the
// head it defaults to.
func TestPullEvidenceSigned(t *testing.T) {
	t.Parallel()
	h := newSignedHarness(t, secrets.RandomKey())
	pub := parsePEMKey(t, h.signingKeyPEM())
	jobs, _ := jobTokens(t, h, "on: push\njobs:\n  review:\n    runs-on: linux\n    permissions: {contents: read, pull-requests: write}\n    steps: [{run: echo}]\n", 1)
	job, bob := h.as(jobs["review"]), h.as(fixture.TokenBob)
	h.srv.Git.Push(fixture.RepoWidgets, "feature/x", "a change", map[string]string{"job.txt": "job\n"})
	cr, err := job.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "a job's", Head: "feature/x", Base: "main"})
	want(t, "the job's pull request", cr, err, 201)
	n := cr.JSON201.Number
	head := cr.JSON201.Head.Sha

	pr, err := job.PutPullArtifactWithResponse(ctx, "acme", "widgets", n, "Visual diff", nil, client.PutIssueArtifact{Body: ptr("no change")})
	want(t, "the job publishes", pr, err, 201)
	vr, err := bob.GetPullArtifactVersionWithResponse(ctx, "acme", "widgets", n, "Visual diff", 1, nil)
	want(t, "the version", vr, err, 200)
	if s := vr.JSON200.Signature; s.State != client.SignatureSigned || !s.Verified {
		t.Fatalf("the job's version: %+v", s)
	}
	sr, err := bob.GetPullArtifactSignatureWithResponse(ctx, "acme", "widgets", n, "Visual diff", 1)
	want(t, "its signature", sr, err, 200)
	st, ok := verifyDSSE(t, sr.Body, pub)
	if !ok {
		t.Fatal("the job's bundle doesn't verify")
	}
	for what, got := range map[string][2]any{
		"subject": {jsonAt(st, "subject", 0, "name"), "acme/widgets/pulls/" + itoa(n) + "/artifacts/1/versions/1"},
		"kind":    {jsonAt(st, "predicate", "issue", "kind"), "pull"},
		"commit":  {jsonAt(st, "predicate", "commit"), head},
		"job":     {jsonAt(st, "predicate", "job", "name"), "review"},
		"run":     {jsonAt(st, "predicate", "run", "number"), float64(1)},
		"by":      {jsonAt(st, "predicate", "by_agent"), false},
	} {
		if got[0] != got[1] {
			t.Errorf("%s: %v, not %v", what, got[0], got[1])
		}
	}
	if jsonAt(st, "predicate", "run", "workflow") == nil || jsonAt(st, "predicate", "writer", "login") == nil {
		t.Errorf("the run's workflow and the writer: %v", jsonAt(st, "predicate"))
	}
	// An issue's number on the pulls path is a 404.
	is := openIssue(t, bob, "widgets", "not a pull")
	nr, err := bob.GetPullArtifactSignatureWithResponse(ctx, "acme", "widgets", is.Number, "Visual diff", 1)
	want(t, "an issue on the pulls path", nr, err, 404)
}

// TestEvidenceSignRetry: when signing fails the write still succeeds; the
// version shows the failure, and the attestations worker signs it once it
// is due and the key opens, from the records as they are then.
func TestEvidenceSignRetry(t *testing.T) {
	t.Parallel()
	seal := &flakySealer{KeyFile: secrets.RandomKey()}
	h := newSignedHarness(t, seal)
	bob := h.as(fixture.TokenBob)
	n := openIssue(t, bob, "widgets", "Retry").Number

	seal.broken.Store(true)
	putArtifact(t, bob, n, "Report", client.PutIssueArtifact{Body: ptr("signed later"), Sign: ptr(true)}, 201)
	v := issueVersion(t, bob, n, "Report", 1)
	if v.Signature.State != client.SignatureFailed || val(v.Signature.Tries) != 1 || !strings.Contains(val(v.Signature.Error), "secret store is down") {
		t.Fatalf("after a failure: %+v", v.Signature)
	}
	if err := h.srv.Server.Attestations(ctx); err != nil {
		t.Fatal(err) // not due for a minute
	}
	if v := issueVersion(t, bob, n, "Report", 1); val(v.Signature.Tries) != 1 {
		t.Fatalf("tried before it was due: %+v", v.Signature)
	}
	h.super(`UPDATE evidence_versions SET sign_next_at = $1, agent_task_number = 9 WHERE sign_next_at IS NOT NULL`, fixture.Now.Add(-time.Second))
	if err := h.srv.Server.Attestations(ctx); err == nil {
		t.Fatal("the worker signed with the store down")
	}
	if v := issueVersion(t, bob, n, "Report", 1); v.Signature.State != client.SignatureFailed || val(v.Signature.Tries) != 2 {
		t.Fatalf("after a second failure: %+v", v.Signature)
	}

	seal.broken.Store(false)
	h.super(`UPDATE evidence_versions SET sign_next_at = $1 WHERE sign_next_at IS NOT NULL`, fixture.Now.Add(-time.Second))
	if err := h.srv.Server.Attestations(ctx); err != nil {
		t.Fatal(err)
	}
	v = issueVersion(t, bob, n, "Report", 1)
	if v.Signature.State != client.SignatureSigned || !v.Signature.Verified || v.Signature.Error != nil {
		t.Fatalf("after the retry: %+v", v.Signature)
	}
	// The key is read once it opens: a replica keeps it for a minute.
	pub := parsePEMKey(t, h.signingKeyPEM())
	st, ok := verifyDSSE(t, issueBundle(t, bob, n, "Report", 1), pub)
	if !ok || jsonAt(st, "predicate", "agent_task", "number") != float64(9) {
		t.Fatalf("the retried bundle: %v %v", ok, jsonAt(st, "predicate"))
	}
	var tries int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT (detail->>'tries')::int FROM audit_log WHERE event = 'evidence.signed'`).Scan(&tries); err != nil || tries != 2 {
		t.Fatalf("the signing's audit: %d %v", tries, err)
	}
	// Signed once: the worker leaves it be.
	if err := h.srv.Server.Attestations(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestEvidenceSignNoKey: without a key (no secret store) a job's or
// agent's version, or one asked to be signed, waits as pending.
func TestEvidenceSignNoKey(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob, agent := h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob)
	n := openIssue(t, bob, "widgets", "No key").Number
	putArtifact(t, bob, n, "Asked", client.PutIssueArtifact{Body: ptr("x"), Sign: ptr(true)}, 201)
	putArtifact(t, agent, n, "Agent notes", client.PutIssueArtifact{Body: ptr("y")}, 201)
	putArtifact(t, bob, n, "Plain", client.PutIssueArtifact{Body: ptr("z")}, 201)
	for name, state := range map[string]client.IssueArtifactSignatureState{
		"Asked": client.SignaturePending, "Agent notes": client.SignaturePending, "Plain": client.SignatureUnsigned} {
		if v := issueVersion(t, bob, n, name, 1); v.Signature.State != state {
			t.Errorf("%s: %+v", name, v.Signature)
		}
	}
	if err := h.srv.Server.Attestations(ctx); err != nil {
		t.Fatal(err)
	}
	r, err := bob.GetIssueArtifactSignatureWithResponse(ctx, "acme", "widgets", n, "Asked", 1)
	want(t, "a pending version's signature", r, err, 404)
}
