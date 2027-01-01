package server_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/actions"
	runnerv1 "github.com/hyperspike/hagane/internal/actions/gen/runner/v1"
	"github.com/hyperspike/hagane/internal/actions/gen/runner/v1/runnerv1connect"
	"github.com/hyperspike/hagane/internal/attest"
	"github.com/hyperspike/hagane/internal/attest/attestkey"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Signed attestations (docs/design/attestations.md). Bundles are checked
// here as an outside verifier would: fetched through the registry's
// referrers API, with the key from its well-known URL, and DSSE's PAE
// rebuilt by hand rather than with internal/attest.

const bundleType = "application/vnd.dev.sigstore.bundle.v0.3+json"

// flakySealer is a key-file sealer whose Open fails while broken is set.
type flakySealer struct {
	*secrets.KeyFile
	broken atomic.Bool
}

func (f *flakySealer) Open(ctx context.Context, v, aad string) (string, error) {
	if f.broken.Load() {
		return "", errors.New("the secret store is down")
	}
	return f.KeyFile.Open(ctx, v, aad)
}

func attestKeys(t *testing.T, h *harness, seal secrets.Sealer) *attestkey.Keyring {
	t.Helper()
	k, err := attestkey.NewKeyring(db.New(h.srv.DB.App), seal, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := k.Init(ctx); err != nil {
		t.Fatal(err)
	}
	return k
}

// jobTokens runs workflow on a push to acme/widgets and gives each job's
// token, as a runner would get it, and the commit.
func jobTokens(t *testing.T, h *harness, workflow string, n int) (map[string]string, string) {
	t.Helper()
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 42 WHERE id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	h.srv.Git.UserIDs = map[string]int64{"bob": 42}
	svc := actions.NewService(&store.Store{Pool: h.srv.DB.App}, actions.Options{URL: h.ts.URL, Now: func() time.Time { return fixture.Now }})
	drain := func() {
		t.Helper()
		if err := errors.Join(h.srv.Pushes(ctx), h.srv.TriggerActions(ctx, svc)); err != nil {
			t.Fatal(err)
		}
	}
	drain()
	head := h.srv.Git.PushAs(fixture.RepoWidgets, "main", "CI", map[string]string{".github/workflows/image.yml": workflow}, 42)
	drain()
	rt, err := h.as(fixture.TokenAlice).CreateRepoRunnerTokenWithResponse(ctx, "acme", "widgets", client.CreateRunnerToken{})
	want(t, "a runner token", rt, err, 201)
	mux := http.NewServeMux()
	mux.Handle(actions.Prefix+"/", svc.Handler())
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	rc := runnerv1connect.NewRunnerServiceClient(ts.Client(), ts.URL+actions.Prefix)
	reg, err := rc.Register(ctx, connect.NewRequest(&runnerv1.RegisterRequest{Name: "r", Token: rt.JSON201.Token, Labels: []string{"linux:host"}}))
	if err != nil {
		t.Fatal(err)
	}
	jobs := map[string]string{}
	for range n {
		req := connect.NewRequest(&runnerv1.FetchTaskRequest{})
		req.Header().Set("x-runner-uuid", reg.Msg.Runner.Uuid)
		req.Header().Set("x-runner-token", reg.Msg.Runner.Token)
		res, err := rc.FetchTask(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		if res.Msg.Task == nil {
			t.Fatal("no task to fetch")
		}
		f := res.Msg.Task.Context.Fields
		jobs[f["job"].GetStringValue()] = f["token"].GetStringValue()
	}
	return jobs, head
}

// fetchPEM is a key from the well-known URLs.
func (o *ociRig) fetchPEM(path string) (*ecdsa.PublicKey, []byte) {
	o.t.Helper()
	res, err := http.Get(o.url + "/.well-known/hagane/" + path)
	if err != nil {
		o.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 {
		o.t.Fatalf("%s: %d %s", path, res.StatusCode, b)
	}
	blk, _ := pem.Decode(b)
	if blk == nil || blk.Type != "PUBLIC KEY" {
		o.t.Fatalf("%s: %s", path, b)
	}
	k, err := x509.ParsePKIXPublicKey(blk.Bytes)
	if err != nil {
		o.t.Fatal(err)
	}
	return k.(*ecdsa.PublicKey), b
}

// bundles are the Sigstore bundles that refer to digest in name, as a
// client finds them: the referrers API, the manifest, its layer.
func (o *ociRig) bundles(bearer, name, digest string) [][]byte {
	o.t.Helper()
	a := o.want("referrers", o.send(bearer, "GET", "/v2/"+name+"/referrers/"+digest+"?artifactType="+url.QueryEscape(bundleType), "", ""), 200)
	var idx struct {
		Manifests []struct {
			Digest       string            `json:"digest"`
			ArtifactType string            `json:"artifactType"`
			Annotations  map[string]string `json:"annotations"`
		} `json:"manifests"`
	}
	if err := json.Unmarshal([]byte(a.body), &idx); err != nil {
		o.t.Fatal(err)
	}
	var out [][]byte
	for _, m := range idx.Manifests {
		if m.ArtifactType != bundleType {
			continue
		}
		a := o.want("the referrer", o.send(bearer, "GET", "/v2/"+name+"/manifests/"+m.Digest, "", ""), 200)
		var man struct {
			Subject struct{ Digest string } `json:"subject"`
			Layers  []struct {
				MediaType, Digest string
			} `json:"layers"`
		}
		if err := json.Unmarshal([]byte(a.body), &man); err != nil || man.Subject.Digest != digest || len(man.Layers) != 1 || man.Layers[0].MediaType != bundleType {
			o.t.Fatalf("referrer %s: %v", a.body, err)
		}
		b := o.want("the bundle", o.send(bearer, "GET", "/v2/"+name+"/blobs/"+man.Layers[0].Digest, "", ""), 200)
		out = append(out, []byte(b.body))
	}
	return out
}

// verifyDSSE checks bundle's signature with pub by hand, and gives its
// statement.
func verifyDSSE(t *testing.T, bundle []byte, pub *ecdsa.PublicKey) (map[string]any, bool) {
	t.Helper()
	var b struct {
		DSSEEnvelope struct {
			Payload, PayloadType string
			Signatures           []struct{ Sig string } `json:"signatures"`
		} `json:"dsseEnvelope"`
	}
	if err := json.Unmarshal(bundle, &b); err != nil || len(b.DSSEEnvelope.Signatures) != 1 {
		t.Fatalf("bundle %s: %v", bundle, err)
	}
	payload, _ := base64.StdEncoding.DecodeString(b.DSSEEnvelope.Payload)
	sig, _ := base64.StdEncoding.DecodeString(b.DSSEEnvelope.Signatures[0].Sig)
	pt := b.DSSEEnvelope.PayloadType
	sum := sha256.Sum256(fmt.Appendf(nil, "DSSEv1 %d %s %d %s", len(pt), pt, len(payload), payload))
	var st map[string]any
	if err := json.Unmarshal(payload, &st); err != nil {
		t.Fatal(err)
	}
	return st, pt == "application/vnd.in-toto+json" && ecdsa.VerifyASN1(pub, sum[:], sig)
}

// jsonAt is the value at path (keys, or [i]) in v.
func jsonAt(v any, path ...any) any {
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m, _ := v.(map[string]any)
			v = m[k]
		case int:
			l, _ := v.([]any)
			if k >= len(l) {
				return nil
			}
			v = l[k]
		}
	}
	return v
}

const attestWorkflow = `on: push
jobs:
  attests:
    runs-on: linux
    permissions: {packages: write, attestations: write}
    steps: [{run: echo}]
  pushes:
    runs-on: linux
    permissions: {packages: write}
    steps: [{run: echo}]
`

// TestAttestations: a job's push gets provenance from Hagane's records,
// signed, as a referrer anyone verifies with the published key; a
// forgery doesn't verify; a job attests a file; a job without
// attestations: write, and a person, are refused; an agent's run and an
// agent's own push name the agent and its person; cosign verifies it.
func TestAttestations(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	keys := attestKeys(t, h, secrets.RandomKey())
	o := newOCIKeys(t, h, 0, "", keys)
	jobs, head := jobTokens(t, h, attestWorkflow, 2)
	if len(jobs) != 2 {
		t.Fatalf("jobs %v", jobs)
	}
	w := o.tok(jobs["attests"], pushTo(ociW))
	d := digestOf(o.push(w, ociW, "v1", "built by a job"))

	pub, pemKey := o.fetchPEM("attestation.pub")
	bob := o.tok(fixture.TokenBob, pushTo(ociW))
	bs := o.bundles(bob, ociW, d)
	if len(bs) != 1 {
		t.Fatalf("%d bundles", len(bs))
	}
	st, ok := verifyDSSE(t, bs[0], pub)
	if !ok {
		t.Fatal("the push's bundle doesn't verify with the published key")
	}
	host := strings.TrimPrefix(o.url, "http://")
	for what, got := range map[string][2]any{
		"type":       {jsonAt(st, "_type"), "https://in-toto.io/Statement/v1"},
		"subject":    {jsonAt(st, "subject", 0, "digest", "sha256"), strings.TrimPrefix(d, "sha256:")},
		"name":       {jsonAt(st, "subject", 0, "name"), host + "/" + ociW},
		"predicate":  {jsonAt(st, "predicateType"), "https://slsa.dev/provenance/v1"},
		"buildType":  {jsonAt(st, "predicate", "buildDefinition", "buildType"), attest.BuildTypeWorkflow},
		"builder":    {jsonAt(st, "predicate", "runDetails", "builder", "id"), o.url + "/actions/runner"},
		"workflow":   {jsonAt(st, "predicate", "buildDefinition", "externalParameters", "workflow", "path"), ".github/workflows/image.yml"},
		"ref":        {jsonAt(st, "predicate", "buildDefinition", "externalParameters", "workflow", "ref"), "refs/heads/main"},
		"commit":     {jsonAt(st, "predicate", "buildDefinition", "resolvedDependencies", 0, "digest", "gitCommit"), head},
		"job":        {jsonAt(st, "predicate", "buildDefinition", "internalParameters", "job"), "attests"},
		"runner":     {jsonAt(st, "predicate", "buildDefinition", "internalParameters", "runner", "name"), "r"},
		"invocation": {jsonAt(st, "predicate", "runDetails", "metadata", "invocationId"), o.url + "/acme/widgets/actions/runs/1/attempts/1"},
	} {
		if fmt.Sprint(got[0]) != fmt.Sprint(got[1]) {
			t.Errorf("%s: %v, want %v", what, got[0], got[1])
		}
	}

	// A forged statement, under Hagane's real signature: the commit changed.
	var raw map[string]any
	_ = json.Unmarshal(bs[0], &raw)
	payload, _ := base64.StdEncoding.DecodeString(jsonAt(raw, "dsseEnvelope", "payload").(string))
	forged := strings.Replace(string(payload), head, strings.Repeat("0", len(head)), 1)
	raw["dsseEnvelope"].(map[string]any)["payload"] = base64.StdEncoding.EncodeToString([]byte(forged))
	fb, _ := json.Marshal(raw)
	if _, ok := verifyDSSE(t, fb, pub); ok || forged == string(payload) {
		t.Error("a forged statement verifies")
	}
	if _, _, err := attest.Verify(fb, map[string]*ecdsa.PublicKey{keys.SigningID(ctx): pub}); err == nil {
		t.Error("Hagane's own verifier takes a forged statement")
	}

	// The API, and the audit log.
	ls, err := o.as(fixture.TokenBob).ListAttestationsWithResponse(ctx, "acme", "widgets", &client.ListAttestationsParams{SubjectDigest: &d})
	want(t, "list", ls, err, 200)
	if it := ls.JSON200.Items; len(it) != 1 || !it[0].Verified || it[0].Source != "push" || it[0].State != "signed" || it[0].Run == nil || it[0].Run.Number != 1 ||
		it[0].Referrer == "" || it[0].KeyId != keys.SigningID(ctx) || it[0].CreatedBy == nil {
		t.Errorf("listed %s", ls.Body)
	}
	if n := o.n(`SELECT count(*) FROM audit_log WHERE event = 'attestation.signed' AND detail->>'subject' = $1 AND actor_kind = 'system'`, d); n != 1 {
		t.Errorf("%d attestation.signed records", n)
	}
	// Pushed again: still the first push's.
	o.push(w, ociW, "v1-again", "built by a job")
	if n := o.n(`SELECT count(*) FROM attestations WHERE subject_digest = $1`, d); n != 1 {
		t.Errorf("%d attestations after a second push", n)
	}

	// A person's push: nothing is signed.
	pd := digestOf(o.push(bob, ociW, "v2", "built by bob"))
	if n := o.n(`SELECT count(*) FROM attestations WHERE subject_digest = $1`, pd); n != 0 {
		t.Error("a person's push got an attestation")
	}

	// A job attests a file.
	file := digestOf("widgets-linux-amd64")
	pt := attest.SLSAProvenance
	made, err := o.as(jobs["attests"]).CreateAttestationWithResponse(ctx, "acme", "widgets",
		client.CreateAttestation{SubjectName: "widgets-linux-amd64", SubjectDigest: file, PredicateType: pt})
	want(t, "a job attests a file", made, err, 201)
	if a := made.JSON201; !a.Verified || a.Source != "job" || a.State != "signed" || a.Referrer != "" {
		t.Errorf("made %s", made.Body)
	}
	if b, _ := json.Marshal(made.JSON201.Bundle); true {
		fst, ok := verifyDSSE(t, b, pub)
		if !ok || jsonAt(fst, "subject", 0, "name") != "widgets-linux-amd64" || jsonAt(fst, "predicate", "buildDefinition", "internalParameters", "job") != "attests" {
			t.Errorf("the file's statement: %v %v", ok, fst)
		}
	}
	if n := o.n(`SELECT count(*) FROM audit_log WHERE event = 'attestation.created' AND detail->>'subject' = $1`, file); n != 1 {
		t.Errorf("%d attestation.created records", n)
	}
	// A predicate of the job's own, stored as the image's referrer too.
	yes := true
	sbom := map[string]any{"spdxVersion": "SPDX-2.3", "name": "widgets"}
	made, err = o.as(jobs["attests"]).CreateAttestationWithResponse(ctx, "acme", "widgets", client.CreateAttestation{SubjectName: host + "/" + ociW,
		SubjectDigest: d, PredicateType: "https://spdx.dev/Document", Predicate: &sbom, PushToRegistry: &yes})
	want(t, "an SBOM attested", made, err, 201)
	if n := len(o.bundles(bob, ociW, d)); n != 2 {
		t.Errorf("%d bundles after the SBOM's", n)
	}
	if n := o.n(`SELECT count(*) FROM attestations WHERE subject_digest = $1 AND state = 'signed' AND referrer <> ''`, d); n != 2 {
		t.Errorf("%d signed referrers", n)
	}

	// Refused.
	for what, c := range map[string]struct {
		token string
		body  client.CreateAttestation
		code  int
	}{
		"a job without attestations: write": {jobs["pushes"], client.CreateAttestation{SubjectName: "x", SubjectDigest: file, PredicateType: pt}, 403},
		"a person":                          {fixture.TokenBob, client.CreateAttestation{SubjectName: "x", SubjectDigest: file, PredicateType: pt}, 403},
		"an agent":                          {fixture.TokenAgentBob, client.CreateAttestation{SubjectName: "x", SubjectDigest: file, PredicateType: pt}, 403},
		"provenance the job wrote": {jobs["attests"], client.CreateAttestation{SubjectName: "x", SubjectDigest: file, PredicateType: pt,
			Predicate: &sbom}, 400},
		"old provenance": {jobs["attests"], client.CreateAttestation{SubjectName: "x", SubjectDigest: file, PredicateType: "https://slsa.dev/provenance/v0.2",
			Predicate: &sbom}, 400},
		"no such version": {jobs["attests"], client.CreateAttestation{SubjectName: "x", SubjectDigest: file, PredicateType: pt, PushToRegistry: &yes}, 422},
	} {
		r, err := o.as(c.token).CreateAttestationWithResponse(ctx, "acme", "widgets", c.body)
		want(t, what, r, err, c.code)
	}
	if n := o.n(`SELECT count(*) FROM attestations WHERE source = 'job'`); n != 2 {
		t.Errorf("%d job attestations after the refusals", n)
	}

	// An agent's run: the agent started it, for bob.
	o.exec(`UPDATE workflow_runs SET trust = 'agent', actor_id = $1`, fixture.AgentBob)
	ad := digestOf(o.push(w, ociW, "agent-1", "built by an agent's run"))
	bs = o.bundles(bob, ociW, ad)
	if len(bs) != 1 {
		t.Fatalf("%d bundles of the agent's run", len(bs))
	}
	ast, ok := verifyDSSE(t, bs[0], pub)
	ip := jsonAt(ast, "predicate", "buildDefinition", "internalParameters")
	if !ok || jsonAt(ip, "actor", "login") != "agent-bob" || jsonAt(ip, "actor", "kind") != "agent" || jsonAt(ip, "on_behalf_of", "login") != "bob" || jsonAt(ip, "trust") != "agent" {
		t.Errorf("the agent's run: %v %v", ok, ip)
	}
	// An agent's own push: who pushed, for whom, and no build.
	ag := o.tok(fixture.TokenAgentBob, pushTo(ociW))
	gd := digestOf(o.push(ag, ociW, "agent-own", "pushed by the agent"))
	bs = o.bundles(bob, ociW, gd)
	if len(bs) != 1 {
		t.Fatalf("%d bundles of the agent's push", len(bs))
	}
	gst, ok := verifyDSSE(t, bs[0], pub)
	if !ok || jsonAt(gst, "predicate", "buildDefinition", "buildType") != attest.BuildTypePush || jsonAt(gst, "predicate", "runDetails", "builder", "id") != o.url+"/registry" ||
		jsonAt(gst, "predicate", "buildDefinition", "internalParameters", "pushed_by", "login") != "agent-bob" ||
		jsonAt(gst, "predicate", "buildDefinition", "internalParameters", "pushed_by", "on_behalf_of", "login") != "bob" {
		t.Errorf("the agent's push: %v %v", ok, gst)
	}

	// cosign, as anyone outside would check it.
	cosign, err := exec.LookPath("cosign")
	if err != nil {
		t.Log("cosign isn't on PATH: verify-attestation not run")
		return
	}
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "attestation.pub")
	if err := os.WriteFile(keyFile, pemKey, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, cosign, append(append([]string{"verify-attestation", "--key", keyFile, "--type", "slsaprovenance1"}, cosignOffline(t, cosign, "verify-attestation")...),
		"--allow-http-registry", "--registry-username", "whoever", "--registry-password", fixture.TokenBob, host+"/"+ociW+"@"+d)...)
	cmd.Env = append(os.Environ(), "HOME="+dir, "DOCKER_CONFIG="+dir, "TUF_ROOT="+filepath.Join(dir, "tuf"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cosign verify-attestation: %v\n%s", err, out)
	}
	t.Logf("cosign verify-attestation passed:\n%s", lastLines(string(out), 3))
	// And a key that isn't Hagane's fails.
	other, err := attest.GenerateFile(filepath.Join(dir, "other.key"))
	if err != nil {
		t.Fatal(err)
	}
	op, _ := attest.PublicPEM(&other.PublicKey)
	_ = os.WriteFile(keyFile, op, 0o600)
	if out, err := exec.CommandContext(ctx, cosign, cmd.Args[1:]...).CombinedOutput(); err == nil {
		t.Errorf("cosign verified with another key:\n%s", out)
	}
}

// cosignOffline is the flags that have cosign's sub verify a signature
// by key alone, with no transparency log entry or signed timestamp: since
// v3.1.7 --rekor-threshold=0 --timestamp-threshold=0, before it
// --insecure-ignore-tlog (and signed timestamps are off by default).
func cosignOffline(t *testing.T, cosign, sub string) []string {
	t.Helper()
	help, _ := exec.CommandContext(t.Context(), cosign, sub, "--help").CombinedOutput()
	if strings.Contains(string(help), "--rekor-threshold") {
		return []string{"--rekor-threshold=0", "--timestamp-threshold=0"}
	}
	return []string{"--insecure-ignore-tlog=true"}
}

func lastLines(s string, n int) string {
	l := strings.Split(strings.TrimSpace(s), "\n")
	if len(l) > n {
		l = l[len(l)-n:]
	}
	return strings.Join(l, "\n")
}

// TestAttestationKeys: after a rotation, both keys are published and
// what the old one signed still verifies; a revoked key's don't.
func TestAttestationKeys(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	keys := attestKeys(t, h, secrets.RandomKey())
	o := newOCIKeys(t, h, 0, "", keys)
	ag := o.tok(fixture.TokenAgentBob, pushTo(ociW))
	bob := o.tok(fixture.TokenBob, pushTo(ociW))
	d1 := digestOf(o.push(ag, ociW, "", "one"))
	k1 := keys.SigningID(ctx)
	k2, err := keys.Rotate(ctx)
	if err != nil || k2 == k1 || keys.SigningID(ctx) != k2 {
		t.Fatalf("rotate: %v %s %s", err, k1, k2)
	}
	d2 := digestOf(o.push(ag, ociW, "", "two"))
	anyone, err := client.NewClientWithResponses(o.url + "/api/v1")
	if err != nil {
		t.Fatal(err)
	}
	ks, err := anyone.ListAttestationKeysWithResponse(ctx) // nobody signed in
	want(t, "the keys", ks, err, 200)
	if it := ks.JSON200.Items; len(it) != 2 || it[0].KeyId != k2 || !it[0].Signs || it[1].KeyId != k1 || it[1].Signs || it[1].RetiredAt == nil ||
		ks.JSON200.Url != o.url+"/.well-known/hagane/attestation.pub" {
		t.Errorf("keys %s", ks.Body)
	}
	old, _ := o.fetchPEM("attestation-keys/" + k1 + ".pub")
	cur, _ := o.fetchPEM("attestation.pub")
	if _, ok := verifyDSSE(t, o.bundles(bob, ociW, d1)[0], old); !ok {
		t.Error("the old key's attestation doesn't verify after the rotation")
	}
	if _, ok := verifyDSSE(t, o.bundles(bob, ociW, d2)[0], cur); !ok {
		t.Error("the new key's doesn't")
	}
	if _, ok := verifyDSSE(t, o.bundles(bob, ociW, d1)[0], cur); ok {
		t.Error("the new key verifies what the old one signed")
	}
	verified := func(d string) bool {
		t.Helper()
		ls, err := o.as(fixture.TokenBob).ListAttestationsWithResponse(ctx, "acme", "widgets", &client.ListAttestationsParams{SubjectDigest: &d})
		want(t, "list", ls, err, 200)
		return len(ls.JSON200.Items) == 1 && ls.JSON200.Items[0].Verified
	}
	if !verified(d1) || !verified(d2) {
		t.Error("not both verified after the rotation")
	}
	if ok, err := keys.Revoke(ctx, k1); !ok || err != nil {
		t.Fatalf("revoke: %v %v", ok, err)
	}
	if verified(d1) || !verified(d2) {
		t.Error("a revoked key's attestation still verifies, or the other doesn't")
	}
	if r, _ := http.Get(o.url + "/.well-known/hagane/attestation-keys/" + k1 + ".pub"); r == nil || r.StatusCode != 404 {
		t.Error("a revoked key is still published")
	}
	if n := o.n(`SELECT count(*) FROM audit_log WHERE event IN ('attestation.key.rotated', 'attestation.key.revoked')`); n < 2 {
		t.Errorf("%d key audit records", n)
	}
}

// TestAttestationRetry: when signing fails, the push still succeeds, and
// the worker signs it later.
func TestAttestationRetry(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	seal := &flakySealer{KeyFile: secrets.RandomKey()}
	keys := attestKeys(t, h, seal)
	o := newOCIKeys(t, h, 0, "", keys)
	seal.broken.Store(true)
	ag := o.tok(fixture.TokenAgentBob, pushTo(ociW))
	d := digestOf(o.push(ag, ociW, "agent-1", "one"))
	if n := o.n(`SELECT count(*) FROM attestations WHERE subject_digest = $1 AND state = 'pending' AND tries = 1 AND error LIKE '%secret store is down%'`, d); n != 1 {
		t.Fatal("the failure isn't recorded")
	}
	if err := o.srv.Attestations(ctx); err != nil {
		t.Fatal(err) // not due yet
	}
	seal.broken.Store(false)
	o.exec(`UPDATE attestations SET next_at = $1`, fixture.Now.Add(-time.Second))
	if err := o.srv.Attestations(ctx); err != nil {
		t.Fatal(err)
	}
	pub, _ := o.fetchPEM("attestation.pub")
	bs := o.bundles(o.tok(fixture.TokenBob, pushTo(ociW)), ociW, d)
	if len(bs) != 1 {
		t.Fatalf("%d bundles after the retry", len(bs))
	}
	if _, ok := verifyDSSE(t, bs[0], pub); !ok {
		t.Error("the retried bundle doesn't verify")
	}
	if n := o.n(`SELECT count(*) FROM audit_log WHERE event = 'attestation.signed' AND (detail->>'tries')::int = 1`); n != 1 {
		t.Error("the retry isn't audited")
	}
}

// TestAttestationFileKey: HAGANE_ATTEST_KEY's key signs, and is
// published beside the database's, which stays published.
func TestAttestationFileKey(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db0 := attestKeys(t, h, secrets.RandomKey())
	dbID := db0.SigningID(ctx)
	file, err := attest.GenerateFile(filepath.Join(t.TempDir(), "key.pem"))
	if err != nil {
		t.Fatal(err)
	}
	k, err := attestkey.NewKeyring(db.New(h.srv.DB.App), secrets.None{}, file, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := k.Init(ctx); err != nil {
		t.Fatal(err)
	}
	fileID, _ := attest.KeyID(&file.PublicKey)
	if k.SigningID(ctx) != fileID || dbID == "" || dbID == fileID {
		t.Fatalf("signing %s, file %s, database %s", k.SigningID(ctx), fileID, dbID)
	}
	if _, err := k.Rotate(ctx); err == nil {
		t.Error("rotated a file's key")
	}
	keys, err := attestkey.Published(ctx, db.New(h.srv.DB.App))
	if err != nil || len(keys) != 2 || keys[0].ID != fileID || keys[0].Source != "file" || keys[1].ID != dbID {
		t.Fatalf("published %v %v", keys, err)
	}
	if n := countRows(t, h, `SELECT count(*) FROM attestation_keys WHERE source = 'file' AND private_key IS NULL`); n != 1 {
		t.Error("the file's private key is in the database")
	}
	// Without a file or a secret store, there's no key, and no error.
	none, _ := attestkey.NewKeyring(db.New(h.srv.DB.App), secrets.None{}, nil, nil)
	if err := none.Init(ctx); err != nil {
		t.Fatal(err)
	}
}

func countRows(t *testing.T, h *harness, query string) (n int) {
	t.Helper()
	if err := h.srv.DB.Super.QueryRow(ctx, query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
