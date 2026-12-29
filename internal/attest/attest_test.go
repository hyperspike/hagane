package attest_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/attest"
)

// checkDSSE verifies bundle as a verifier that knows only the formats
// would: DSSE's PAE rebuilt here, not with attest's code.
func checkDSSE(t *testing.T, bundle []byte, pub *ecdsa.PublicKey) (map[string]any, bool) {
	t.Helper()
	var b struct {
		MediaType            string `json:"mediaType"`
		VerificationMaterial struct {
			PublicKey struct{ Hint string } `json:"publicKey"`
		} `json:"verificationMaterial"`
		DSSEEnvelope struct {
			Payload     string `json:"payload"`
			PayloadType string `json:"payloadType"`
			Signatures  []struct {
				Sig string `json:"sig"`
			} `json:"signatures"`
		} `json:"dsseEnvelope"`
	}
	if err := json.Unmarshal(bundle, &b); err != nil {
		t.Fatal(err)
	}
	if b.MediaType != "application/vnd.dev.sigstore.bundle.v0.3+json" || b.DSSEEnvelope.PayloadType != "application/vnd.in-toto+json" {
		t.Fatalf("bundle %s", bundle)
	}
	payload, err := base64.StdEncoding.DecodeString(b.DSSEEnvelope.Payload)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := base64.StdEncoding.DecodeString(b.DSSEEnvelope.Signatures[0].Sig)
	if err != nil {
		t.Fatal(err)
	}
	pt := b.DSSEEnvelope.PayloadType
	sum := sha256.Sum256(fmt.Appendf(nil, "DSSEv1 %d %s %d %s", len(pt), pt, len(payload), payload))
	var st map[string]any
	if err := json.Unmarshal(payload, &st); err != nil {
		t.Fatal(err)
	}
	return st, ecdsa.VerifyASN1(pub, sum[:], sig)
}

func newKey(t *testing.T) *attest.KeySigner {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := attest.NewKeySigner(k)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSignAndVerify(t *testing.T) {
	t.Parallel()
	s, other := newKey(t), newKey(t)
	var f attest.Facts
	f.Repository.ID, f.Repository.Owner, f.Repository.Name = "r1", "acme", "widgets"
	f.Run = &attest.Run{ID: 9, Number: 7, Attempt: 1, Workflow: ".github/workflows/image.yml", Event: "push", Ref: "refs/heads/main",
		SHA: "abc", SourceSHA: "abc", Trust: "agent", Job: "build", StartedAt: time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC),
		Actor: &attest.Who{Login: "fix-bot", Kind: "agent", OnBehalfOf: &attest.Who{Login: "alice", Kind: "user"}}}
	digest := "sha256:" + strings.Repeat("ab", 32)
	st, err := attest.NewStatement("hagane.example/acme/widgets", digest, attest.SLSAProvenance, attest.NewProvenance("https://hagane.example/", &f, ""))
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := attest.Sign(context.Background(), s, st)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := checkDSSE(t, bundle, &s.Key.PublicKey)
	if !ok {
		t.Fatal("the signature doesn't verify by hand")
	}
	pred := got["predicate"].(map[string]any)
	if got["predicateType"] != attest.SLSAProvenance || got["subject"].([]any)[0].(map[string]any)["digest"].(map[string]any)["sha256"] != strings.Repeat("ab", 32) {
		t.Errorf("statement %v", got)
	}
	rd := pred["runDetails"].(map[string]any)
	bd := pred["buildDefinition"].(map[string]any)
	ip := bd["internalParameters"].(map[string]any)
	if rd["builder"].(map[string]any)["id"] != "https://hagane.example/actions/runner" ||
		rd["metadata"].(map[string]any)["invocationId"] != "https://hagane.example/acme/widgets/actions/runs/7/attempts/1" ||
		bd["externalParameters"].(map[string]any)["workflow"].(map[string]any)["path"] != ".github/workflows/image.yml" ||
		ip["actor"].(map[string]any)["login"] != "fix-bot" || ip["on_behalf_of"].(map[string]any)["login"] != "alice" {
		t.Errorf("predicate %v", pred)
	}
	if _, by, err := attest.Verify(bundle, map[string]*ecdsa.PublicKey{s.KeyID(): &s.Key.PublicKey, other.KeyID(): &other.Key.PublicKey}); err != nil || by != s.KeyID() {
		t.Errorf("verify: %v %s", err, by)
	}
	// A key that didn't sign it, even named as the hint's.
	if _, _, err := attest.Verify(bundle, map[string]*ecdsa.PublicKey{s.KeyID(): &other.Key.PublicKey}); err == nil {
		t.Error("another key verified it")
	}

	// A forged statement, under the real signature.
	var raw map[string]any
	_ = json.Unmarshal(bundle, &raw)
	env := raw["dsseEnvelope"].(map[string]any)
	forged := strings.Replace(string(st), `"gitCommit":"abc"`, `"gitCommit":"evil"`, 1)
	if forged == string(st) {
		t.Fatal("nothing forged")
	}
	env["payload"] = base64.StdEncoding.EncodeToString([]byte(forged))
	fb, _ := json.Marshal(raw)
	if _, ok := checkDSSE(t, fb, &s.Key.PublicKey); ok {
		t.Error("a forged statement verifies by hand")
	}
	if _, _, err := attest.Verify(fb, map[string]*ecdsa.PublicKey{s.KeyID(): &s.Key.PublicKey}); err == nil {
		t.Error("a forged statement verifies")
	}
	// Signed by another key, claiming to be Hagane's.
	evil, _ := attest.Sign(context.Background(), other, []byte(forged))
	_ = json.Unmarshal(evil, &raw)
	raw["verificationMaterial"].(map[string]any)["publicKey"].(map[string]any)["hint"] = s.KeyID()
	eb, _ := json.Marshal(raw)
	if _, _, err := attest.Verify(eb, map[string]*ecdsa.PublicKey{s.KeyID(): &s.Key.PublicKey}); err == nil {
		t.Error("another key's signature verifies")
	}
}

func TestPushProvenance(t *testing.T) {
	t.Parallel()
	var f attest.Facts
	f.Repository.Owner, f.Repository.Name = "acme", "widgets"
	f.PushedBy = &attest.Who{Login: "agent-bob", Kind: "agent", OnBehalfOf: &attest.Who{Login: "bob", Kind: "user"}}
	p := attest.NewProvenance("https://h", &f, "h/acme/widgets")
	if p.BuildDefinition.BuildType != attest.BuildTypePush || p.RunDetails.Builder.ID != "https://h/registry" || len(p.BuildDefinition.ResolvedDependencies) != 0 {
		t.Errorf("%+v", p)
	}
}

func TestKeyFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "key.pem")
	k, err := attest.GenerateFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := attest.GenerateFile(path); err == nil {
		t.Error("overwrote a key")
	}
	got, err := attest.LoadFile(path)
	if err != nil || !got.Equal(k) {
		t.Fatalf("%v", err)
	}
}

// TestEvidenceStatement: a signed version's statement round-trips through
// Sign and Verify, and CheckEvidence finds each way it isn't the version
// asked about.
func TestEvidenceStatement(t *testing.T) {
	t.Parallel()
	k := newKey(t)
	const body = "# Review\n"
	p := &attest.EvidencePredicate{Instance: "https://h", Repository: attest.EvidenceRepo{ID: "r1", Owner: "acme", Name: "widgets"},
		Issue: attest.EvidenceIssue{ID: "i1", Number: 7, Kind: "pull"}, Artifact: attest.EvidenceItem{ID: "a1", Number: 2, Name: "Review", Type: "generic"},
		Version: attest.EvidenceVer{ID: "v1", Number: 3, Size: int64(len(body))}, Commit: "abc",
		Writer: &attest.Who{Login: "reviewer", Kind: "agent"}, AgentTask: &attest.EvidenceTask{Number: 4}, ByAgent: true}
	st, err := attest.NewEvidenceStatement(p, attest.ContentDigest([]byte(body)))
	if err != nil {
		t.Fatal(err)
	}
	b, err := attest.Sign(context.Background(), k, st)
	if err != nil {
		t.Fatal(err)
	}
	pems, err := attest.PublicPEM(&k.Key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := attest.ParsePublicPEMs(append(append([]byte{}, pems...), pems...))
	if err != nil || len(keys) != 2 || keys[0].ID != k.KeyID() {
		t.Fatalf("keys: %v %v", keys, err)
	}
	got, by, err := attest.Verify(b, attest.ByID(keys))
	if err != nil || by != k.KeyID() || got.Subject[0].Name != "acme/widgets/pulls/7/artifacts/2/versions/3" {
		t.Fatalf("verify: %v %v %+v", by, err, got)
	}
	want := attest.EvidenceWant{Content: []byte(body), Owner: "ACME", Name: "widgets", Issue: 7, Artifact: 2, Version: 3, Commit: "abc"}
	if pr, err := attest.CheckEvidence(got, want); err != nil || pr.AgentTask.Number != 4 || !pr.ByAgent {
		t.Fatalf("check: %+v %v", pr, err)
	}
	for what, w := range map[string]attest.EvidenceWant{
		"content":  {Content: []byte("other")},
		"digest":   {Digest: attest.ContentDigest([]byte("other"))},
		"repo":     {Owner: "acme", Name: "gadgets"},
		"repo id":  {RepoID: "r2"},
		"issue":    {Issue: 8},
		"artifact": {Artifact: 1},
		"version":  {Version: 2},
		"id":       {VersionID: "v2"},
		"commit":   {Commit: "def"},
	} {
		if _, err := attest.CheckEvidence(got, w); err == nil {
			t.Errorf("%s: no difference found", what)
		}
	}
	if _, err := attest.CheckEvidence(got, attest.EvidenceWant{RepoID: "r1"}); err != nil {
		t.Errorf("by repo id: %v", err)
	}
	if _, err := attest.CheckEvidence(&attest.Statement{Type: attest.StatementType, PredicateType: attest.SLSAProvenance}, want); err == nil {
		t.Error("provenance taken for evidence")
	}
}
