package auditlake_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	"github.com/apache/iceberg-go/table"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/hyperspike/hagane/internal/auditlake"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/secrets"
)

// recorder records the requests that pass through it.
type recorder struct {
	mu   sync.Mutex
	reqs []*http.Request
}

func (rc *recorder) RoundTrip(r *http.Request) (*http.Response, error) {
	rc.mu.Lock()
	rc.reqs = append(rc.reqs, r.Clone(r.Context()))
	rc.mu.Unlock()
	return http.DefaultTransport.RoundTrip(r)
}

func (rc *recorder) all() []*http.Request {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return append([]*http.Request(nil), rc.reqs...)
}

// container runs image for t, exposing port; it skips t without Docker.
func runContainer(t *testing.T, image, port string, cmd []string, ready wait.Strategy) string {
	t.Helper()
	if testing.Short() {
		t.Skip("needs Docker")
	}
	ctr, err := testcontainers.Run(ctx, image, testcontainers.WithCmd(cmd...), testcontainers.WithExposedPorts(port),
		testcontainers.WithWaitStrategy(ready))
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Skipf("no %s: %v", image, err)
	}
	ep, err := ctr.PortEndpoint(ctx, port, "http")
	if err != nil {
		t.Fatal(err)
	}
	return ep
}

func through(t *testing.T, meta []byte) string {
	t.Helper()
	m, err := table.ParseMetadataBytes(meta)
	if err != nil {
		t.Fatal(err)
	}
	if m.CurrentSnapshot() == nil {
		t.Fatal("no snapshot")
	}
	return m.CurrentSnapshot().Summary.Properties["hagane.through-seq"]
}

// TestExportGCS: a gs:// warehouse on fake-gcs-server, by workload
// identity federation (Hagane's token exchanged at a fake GCP STS), each
// upload naming the Cloud KMS key.
func TestExportGCS(t *testing.T) {
	t.Parallel()
	l := setup(t)
	ep := runContainer(t, "fsouza/fake-gcs-server:latest", "4443/tcp", []string{"-scheme", "http", "-port", "4443", "-backend", "memory"},
		wait.ForHTTP("/storage/v1/b").WithPort("4443/tcp").WithStartupTimeout(2*time.Minute))
	// Its resumable uploads say where to go on: here.
	cfg, _ := http.NewRequest(http.MethodPut, ep+"/_internal/config", strings.NewReader(fmt.Sprintf(`{"externalUrl": %q}`, ep)))
	cfg.Header.Set("Content-Type", "application/json")
	if res, err := http.DefaultClient.Do(cfg); err != nil || res.StatusCode != 200 {
		t.Fatalf("configure fake-gcs-server: %v %v", res, err)
	}
	if res, err := http.Post(ep+"/storage/v1/b", "application/json", strings.NewReader(`{"name": "lake"}`)); err != nil || res.StatusCode != 200 {
		t.Fatalf("make the bucket: %v %v", res, err)
	}
	var mu sync.Mutex
	var exchanged url.Values
	sts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		mu.Lock()
		exchanged = r.PostForm
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"access_token": "federated", "issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
			"token_type": "Bearer", "expires_in": 3600}`)
	}))
	t.Cleanup(sts.Close)
	provider := "//iam.googleapis.com/projects/1/locations/global/workloadIdentityPools/hagane/providers/acme"
	kms := "projects/p/locations/europe-west4/keyRings/audit/cryptoKeys/lake"
	if _, err := l.d.Super.Exec(ctx, `UPDATE audit_lakes SET warehouse = 'gs://lake/acme', auth = 'web_identity', access_key_id = '',
		secret = '', audience = $1, sts_endpoint = $2, endpoint = $3, kms_key = $4`, provider, sts.URL, ep, kms); err != nil {
		t.Fatal(err)
	}
	person(t, l.d.Super, "lake.one")
	rc := &recorder{}
	x := auditlake.New(l.d.App, auditlake.Options{Secrets: l.seal, Keys: l.keys, Tokens: signer{}, HTTP: &http.Client{Transport: rc},
		Now: func() time.Time { return fixture.Now.Add(time.Hour) }})
	if rs := runWith(t, x); len(rs) != 1 || rs[0].Records == 0 {
		t.Fatalf("run %+v", rs)
	}
	mu.Lock()
	if exchanged.Get("audience") != provider || exchanged.Get("subject_token") != "token-for:enterprise:acme:audit-lake:https:"+provider ||
		exchanged.Get("subject_token_type") != "urn:ietf:params:oauth:token-type:jwt" {
		t.Fatalf("STS was asked %v", exchanged)
	}
	mu.Unlock()
	uploads := 0
	for _, r := range rc.all() {
		if strings.Contains(r.URL.Path, "/upload/storage/v1/b/lake/o") && r.Method == http.MethodPost {
			uploads++
			if r.URL.Query().Get("kmsKeyName") != kms || r.Header.Get("Authorization") != "Bearer federated" {
				t.Fatalf("an upload without the key or the token: %s %v", r.URL, r.Header)
			}
		}
	}
	if uploads < 3 {
		t.Fatalf("%d uploads", uploads)
	}
	res, err := http.Get(ep + "/storage/v1/b/lake/o/" + url.PathEscape("acme/audit_events/metadata/version-hint.text") + "?alt=media")
	if err != nil {
		t.Fatal(err)
	}
	hint, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	res, err = http.Get(ep + "/storage/v1/b/lake/o/" + url.PathEscape("acme/audit_events/metadata/v"+strings.TrimSpace(string(hint))+".metadata.json") + "?alt=media")
	if err != nil {
		t.Fatal(err)
	}
	meta, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if got := through(t, meta); got != fmt.Sprint(count(t, l.d.Super)) {
		t.Fatalf("the table is through %s of %d", got, count(t, l.d.Super))
	}
}

// Azurite's well-known account.
const (
	azAccount = "devstoreaccount1"
	azKey     = "Eby8vdM02xNOcqFlqUwJPLlmEtlCDXJ1OUzFT50uSRZ6IFsuFq2UVErCz4I6tq/K1SZFPTOtr/KBHBeksoGMGw=="
)

// TestExportAzure: an abfss:// warehouse on Azurite with the account's
// shared key, each blob written under the encryption scope.
func TestExportAzure(t *testing.T) {
	t.Parallel()
	l := setup(t)
	ep := runContainer(t, "mcr.microsoft.com/azure-storage/azurite:latest", "10000/tcp",
		[]string{"azurite-blob", "--blobHost", "0.0.0.0", "--loose", "--skipApiVersionCheck", "--inMemoryPersistence"},
		wait.ForListeningPort("10000/tcp").WithStartupTimeout(2*time.Minute))
	svc := ep + "/" + azAccount
	cred, err := azblob.NewSharedKeyCredential(azAccount, azKey)
	if err != nil {
		t.Fatal(err)
	}
	cc, err := container.NewClientWithSharedKeyCredential(svc+"/lake", cred, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cc.Create(ctx, nil); err != nil {
		t.Fatal(err)
	}
	sealed, err := l.seal.Seal(ctx, azKey, secrets.AAD("audit_lakes", "secret", fixture.EnterpriseAcme))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.d.Super.Exec(ctx, `UPDATE audit_lakes SET warehouse = $1, auth = 'static', access_key_id = '', secret = $2,
		endpoint = $3, kms_key = 'audit-scope'`, "abfss://lake@"+azAccount+".dfs.core.windows.net/acme", sealed, svc); err != nil {
		t.Fatal(err)
	}
	person(t, l.d.Super, "lake.one")
	rc := &recorder{}
	x := auditlake.New(l.d.App, auditlake.Options{Secrets: l.seal, Keys: l.keys, HTTP: &http.Client{Transport: rc},
		Now: func() time.Time { return fixture.Now.Add(time.Hour) }})
	if rs := runWith(t, x); len(rs) != 1 || rs[0].Records == 0 {
		t.Fatalf("run %+v", rs)
	}
	puts := 0
	for _, r := range rc.all() {
		if r.Method == http.MethodPut {
			puts++
			if r.Header.Get("x-ms-encryption-scope") != "audit-scope" {
				t.Fatalf("a write without the scope: %s %v", r.URL, r.Header)
			}
		}
	}
	if puts < 3 {
		t.Fatalf("%d writes", puts)
	}
	get := func(key string) []byte {
		t.Helper()
		res, err := cc.NewBlobClient(key).DownloadStream(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		_, _ = io.Copy(&b, res.Body)
		_ = res.Body.Close()
		return b.Bytes()
	}
	hint := strings.TrimSpace(string(get("acme/audit_events/metadata/version-hint.text")))
	meta := get("acme/audit_events/metadata/v" + hint + ".metadata.json")
	if got := through(t, meta); got != fmt.Sprint(count(t, l.d.Super)) {
		t.Fatalf("the table is through %s of %d", got, count(t, l.d.Super))
	}
	var m map[string]any
	if err := json.Unmarshal(meta, &m); err != nil || !strings.HasPrefix(fmt.Sprint(m["location"]), "abfss://lake@") {
		t.Fatalf("the table's location %v", m["location"])
	}
}

// TestExportAzureWebIdentity: the token Hagane signs is the client
// assertion of the app registration's federated credential, at a fake
// Entra ID, and the blob requests carry what Entra gave back.
func TestExportAzureWebIdentity(t *testing.T) {
	t.Parallel()
	l := setup(t)
	tenant, client := "0b5d9a6c-0000-4000-8000-00000000000a", "0b5d9a6c-0000-4000-8000-00000000000b"
	var mu sync.Mutex
	var assertion url.Values
	var blobAuth []string
	entra := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		base := "https://" + r.Host + "/" + tenant
		switch {
		case strings.HasSuffix(r.URL.Path, "/openid-configuration"):
			fmt.Fprintf(w, `{"token_endpoint": %q, "authorization_endpoint": %q, "issuer": %q}`,
				base+"/oauth2/v2.0/token", base+"/oauth2/v2.0/authorize", base+"/v2.0")
		case strings.HasSuffix(r.URL.Path, "/oauth2/v2.0/token"):
			_ = r.ParseForm()
			mu.Lock()
			assertion = r.PostForm
			mu.Unlock()
			fmt.Fprint(w, `{"token_type": "Bearer", "expires_in": 3600, "access_token": "entra-token"}`)
		default: // the blob service
			mu.Lock()
			blobAuth = append(blobAuth, r.Header.Get("Authorization"))
			mu.Unlock()
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	t.Cleanup(entra.Close)
	if _, err := l.d.Super.Exec(ctx, `UPDATE audit_lakes SET warehouse = $1, auth = 'web_identity', access_key_id = '', secret = '',
		tenant_id = $2, client_id = $3, audience = $4, sts_endpoint = $5, endpoint = $6`,
		"abfss://lake@acme.dfs.core.windows.net/audit", tenant, client, auditlake.AzureAudience, entra.URL, entra.URL+"/acme"); err != nil {
		t.Fatal(err)
	}
	person(t, l.d.Super, "lake.one")
	x := auditlake.New(l.d.App, auditlake.Options{Secrets: l.seal, Keys: l.keys, Tokens: signer{}, HTTP: entra.Client(),
		Now: func() time.Time { return fixture.Now.Add(time.Hour) }})
	rs, err := x.Run(ctx)
	if err != nil || len(rs) != 1 || rs[0].Err == nil {
		t.Fatalf("run %+v %v: the fake blob service refuses everything", rs, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if assertion.Get("client_assertion") != "token-for:enterprise:acme:audit-lake:"+auditlake.AzureAudience ||
		assertion.Get("client_id") != client || assertion.Get("grant_type") != "client_credentials" {
		t.Fatalf("Entra was sent %v", assertion)
	}
	if len(blobAuth) == 0 || blobAuth[0] != "Bearer entra-token" {
		t.Fatalf("the blob service was sent %v", blobAuth)
	}
}
