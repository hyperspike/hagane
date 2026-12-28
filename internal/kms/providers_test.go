package kms

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/kms/apiv1/kmspb"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/security/keyvault/azkeys"
	"github.com/aws/aws-sdk-go-v2/aws"
	awskms "github.com/aws/aws-sdk-go-v2/service/kms"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/hyperspike/hagane/internal/secrets"
)

var ctx = context.Background()

// conformance is what every KEK must do: unwrap what it wrapped, under the
// same associated data only.
func conformance(t *testing.T, k KEK) {
	t.Helper()
	dek := make([]byte, 32)
	_, _ = rand.Read(dek)
	aad := []byte("hagane:dek:1:e:org:o")
	w, err := k.Wrap(ctx, dek, aad)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(w, dek) {
		t.Fatal("the wrapped key holds the key")
	}
	got, err := k.Unwrap(ctx, w, aad)
	if err != nil || !bytes.Equal(got, dek) {
		t.Fatalf("unwrap: %x %v", got, err)
	}
	if _, err := k.Unwrap(ctx, w, []byte("hagane:dek:2:e:org:o")); err == nil {
		t.Fatal("unwrapped under other associated data")
	}
}

func TestConfigCheck(t *testing.T) {
	t.Parallel()
	good := []Config{
		{Provider: AWS, Key: "arn:aws:kms:eu-west-1:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab"},
		{Provider: AWS, Key: "arn:aws:kms:eu-west-1:111122223333:alias/hagane", RoleARN: "arn:aws:iam::111122223333:role/hagane", ExternalID: "x"},
		{Provider: GCP, Key: "projects/p/locations/europe-west1/keyRings/r/cryptoKeys/k", ServiceAccount: "kms@p.iam.gserviceaccount.com"},
		{Provider: Azure, Key: "https://acme.vault.azure.net/keys/hagane"},
		{Provider: Azure, Key: "https://acme.vault.azure.net/keys/hagane/0123", TenantID: "t", ClientID: "c"},
		{Provider: OpenBao, Key: "acme"},
		{Provider: Instance},
	}
	for _, c := range good {
		if err := c.Check(); err != nil {
			t.Errorf("%+v: %v", c, err)
		}
	}
	bad := []Config{
		{Provider: "pkcs11", Key: "x"},
		{Provider: AWS, Key: "1234abcd"},
		{Provider: AWS, Key: "arn:aws:kms:eu-west-1:1:key/x", ExternalID: "x"},
		{Provider: AWS, Key: "arn:aws:kms:eu-west-1:1:key/x", ServiceAccount: "a@b"},
		{Provider: GCP, Key: "projects/p/cryptoKeys/k"},
		{Provider: Azure, Key: "http://acme.vault.azure.net/keys/hagane"},
		{Provider: Azure, Key: "https://acme.vault.azure.net/secrets/hagane"},
		{Provider: Azure, Key: "https://acme.vault.azure.net/keys/hagane", TenantID: "t"},
		{Provider: OpenBao, Key: "transit/acme"},
		{Provider: Instance, Key: "x"},
	}
	for _, c := range bad {
		if err := c.Check(); err == nil {
			t.Errorf("%+v passed", c)
		}
	}
	c, err := ParseConfig(AWS, good[1].Key, good[1].Options())
	if err != nil || c != good[1] {
		t.Fatalf("round trip: %+v %v", c, err)
	}
}

func TestFake(t *testing.T) {
	t.Parallel()
	k := NewFakeKEK()
	conformance(t, k)
	w, _ := k.Wrap(ctx, make([]byte, 32), nil)
	k.SetDisabled(true)
	if _, err := k.Unwrap(ctx, w, nil); !errors.Is(err, ErrRefused) {
		t.Fatalf("disabled: %v", err)
	}
	k.SetDisabled(false)
	k.SetUnreachable(true)
	if _, err := k.Unwrap(ctx, w, nil); err == nil || errors.Is(err, ErrRefused) {
		t.Fatalf("unreachable is no refusal: %v", err)
	}
}

func TestInstance(t *testing.T) {
	t.Parallel()
	p := &Providers{Instance: secrets.RandomKey()}
	k, err := p.Open(ctx, Config{Provider: Instance})
	if err != nil {
		t.Fatal(err)
	}
	conformance(t, k)
	if _, err := (&Providers{Instance: secrets.None{}}).Open(ctx, Config{Provider: Instance}); !errors.Is(err, ErrRefused) {
		t.Fatalf("no store: %v", err)
	}
}

// TestAWS runs against LocalStack's KMS (HAGANE_TEST_LOCALSTACK_IMAGE
// overrides the image). 4.9 is the last community image that runs without
// an account's token.
func TestAWS(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("needs Docker")
	}
	image := "localstack/localstack:4.9"
	if v := os.Getenv("HAGANE_TEST_LOCALSTACK_IMAGE"); v != "" {
		image = v
	}
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{Started: true,
		ContainerRequest: testcontainers.ContainerRequest{
			Image: image, Env: map[string]string{"SERVICES": "kms,sts"},
			ExposedPorts: []string{"4566/tcp"},
			WaitingFor:   wait.ForHTTP("/_localstack/health").WithPort("4566/tcp").WithStartupTimeout(3 * time.Minute),
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ctr.Terminate(ctx) })
	host, _ := ctr.Host(ctx)
	port, _ := ctr.MappedPort(ctx, "4566/tcp")
	endpoint := "http://" + net.JoinHostPort(host, port.Port())
	// LocalStack takes any credentials.
	creds := aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{AccessKeyID: "test", SecretAccessKey: "test"}, nil
	})
	admin := awskms.New(awskms.Options{Region: "eu-west-1", BaseEndpoint: aws.String(endpoint), Credentials: creds})
	key, err := admin.CreateKey(ctx, &awskms.CreateKeyInput{Description: aws.String("hagane test")})
	if err != nil {
		t.Fatal(err)
	}
	arn := aws.ToString(key.KeyMetadata.Arn)
	p := &Providers{AWSEndpoint: endpoint, AWSCredentials: creds}
	k, err := p.Open(ctx, Config{Provider: AWS, Key: arn})
	if err != nil {
		t.Fatal(err)
	}
	conformance(t, k)

	// Through an alias, and with a role assumed (LocalStack's STS answers
	// any role).
	if _, err := admin.CreateAlias(ctx, &awskms.CreateAliasInput{AliasName: aws.String("alias/hagane"), TargetKeyId: key.KeyMetadata.KeyId}); err != nil {
		t.Fatal(err)
	}
	alias := strings.Replace(arn, "key/"+aws.ToString(key.KeyMetadata.KeyId), "alias/hagane", 1)
	ka, err := p.Open(ctx, Config{Provider: AWS, Key: alias, RoleARN: "arn:aws:iam::000000000000:role/hagane", ExternalID: "acme"})
	if err != nil {
		t.Fatal(err)
	}
	conformance(t, ka)

	dek := make([]byte, 32)
	w, err := k.Wrap(ctx, dek, []byte("a"))
	if err != nil {
		t.Fatal(err)
	}
	// Disabling the key refuses, for good; enabling it again works.
	if _, err := admin.DisableKey(ctx, &awskms.DisableKeyInput{KeyId: key.KeyMetadata.KeyId}); err != nil {
		t.Fatal(err)
	}
	if _, err := k.Unwrap(ctx, w, []byte("a")); !errors.Is(err, ErrRefused) {
		t.Fatalf("disabled: %v", err)
	}
	if _, err := admin.EnableKey(ctx, &awskms.EnableKeyInput{KeyId: key.KeyMetadata.KeyId}); err != nil {
		t.Fatal(err)
	}
	if got, err := k.Unwrap(ctx, w, []byte("a")); err != nil || !bytes.Equal(got, dek) {
		t.Fatalf("enabled again: %v", err)
	}
	// Scheduled for deletion is refused too.
	if _, err := admin.ScheduleKeyDeletion(ctx, &awskms.ScheduleKeyDeletionInput{KeyId: key.KeyMetadata.KeyId, PendingWindowInDays: aws.Int32(7)}); err != nil {
		t.Fatal(err)
	}
	if _, err := k.Unwrap(ctx, w, []byte("a")); !errors.Is(err, ErrRefused) {
		t.Fatalf("pending deletion: %v", err)
	}
	// A key that was never there.
	gone, _ := p.Open(ctx, Config{Provider: AWS, Key: "arn:aws:kms:eu-west-1:000000000000:key/00000000-0000-0000-0000-000000000000"})
	if _, err := gone.Wrap(ctx, dek, nil); !errors.Is(err, ErrRefused) {
		t.Fatalf("no such key: %v", err)
	}
}

// fakeCloudKMS is Cloud KMS's Encrypt and Decrypt, in process, for the
// real client to talk to.
type fakeCloudKMS struct {
	kmspb.UnimplementedKeyManagementServiceServer
	k        *FakeKEK
	disabled atomic.Bool
}

func (f *fakeCloudKMS) Encrypt(_ context.Context, r *kmspb.EncryptRequest) (*kmspb.EncryptResponse, error) {
	if f.disabled.Load() {
		return nil, status.Error(codes.FailedPrecondition, r.Name+"/cryptoKeyVersions/1 is not enabled, current state is: DISABLED.")
	}
	if r.PlaintextCrc32C.GetValue() != crc(r.Plaintext).GetValue() {
		return nil, status.Error(codes.InvalidArgument, "checksum")
	}
	ct, _ := f.k.Wrap(context.Background(), r.Plaintext, r.AdditionalAuthenticatedData)
	return &kmspb.EncryptResponse{Name: r.Name + "/cryptoKeyVersions/1", Ciphertext: ct, CiphertextCrc32C: crc(ct),
		VerifiedPlaintextCrc32C: true, VerifiedAdditionalAuthenticatedDataCrc32C: true}, nil
}

func (f *fakeCloudKMS) Decrypt(_ context.Context, r *kmspb.DecryptRequest) (*kmspb.DecryptResponse, error) {
	if f.disabled.Load() {
		return nil, status.Error(codes.FailedPrecondition, r.Name+"/cryptoKeyVersions/1 is not enabled, current state is: DISABLED.")
	}
	pt, err := f.k.Unwrap(context.Background(), r.Ciphertext, r.AdditionalAuthenticatedData)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "Decryption failed: the ciphertext is invalid.")
	}
	return &kmspb.DecryptResponse{Plaintext: pt, PlaintextCrc32C: crc(pt), UsedPrimary: true}, nil
}

// TestGCP runs the Cloud KMS client against fakeCloudKMS: the request and
// answer shapes, the checksums and the refusals, not Google's service.
func TestGCP(t *testing.T) {
	t.Parallel()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeCloudKMS{k: NewFakeKEK()}
	gs := grpc.NewServer()
	kmspb.RegisterKeyManagementServiceServer(gs, fake)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	p := &Providers{GCP: []option.ClientOption{option.WithEndpoint(lis.Addr().String()), option.WithoutAuthentication(),
		option.WithGRPCDialOption(grpc.WithTransportCredentials(insecure.NewCredentials()))}}
	k, err := p.Open(ctx, Config{Provider: GCP, Key: "projects/p/locations/global/keyRings/r/cryptoKeys/k"})
	if err != nil {
		t.Fatal(err)
	}
	conformance(t, k)
	w, _ := k.Wrap(ctx, make([]byte, 32), nil)
	fake.disabled.Store(true)
	if _, err := k.Unwrap(ctx, w, nil); !errors.Is(err, ErrRefused) {
		t.Fatalf("disabled: %v", err)
	}
	fake.disabled.Store(false)
	gs.Stop()
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := k.Unwrap(cctx, w, nil); err == nil || errors.Is(err, ErrRefused) {
		t.Fatalf("unreachable is no refusal: %v", err)
	}
}

// fakeVault is Key Vault's wrapkey and unwrapkey with an RSA key, behind
// its bearer challenge, for the real client.
type fakeVault struct {
	key      *rsa.PrivateKey
	disabled atomic.Bool
	authed   atomic.Int64
}

func (v *fakeVault) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer fake-token" {
		w.Header().Set("WWW-Authenticate", `Bearer authorization="https://login.microsoftonline.com/tenant", resource="https://vault.azure.net"`)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	v.authed.Add(1)
	p := strings.Split(strings.Trim(r.URL.Path, "/"), "/") // keys/<name>[/<version>]/<op>
	if len(p) == 3 {
		p = []string{p[0], p[1], "", p[2]}
	}
	if len(p) != 4 || p[0] != "keys" || p[1] != "hagane" {
		http.Error(w, `{"error":{"code":"KeyNotFound","message":"no such key"}}`, http.StatusNotFound)
		return
	}
	if v.disabled.Load() {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"Forbidden","message":"Operation is not allowed on a disabled key."}}`))
		return
	}
	var in struct{ Alg, Value string }
	_ = json.NewDecoder(r.Body).Decode(&in)
	b, err := base64.RawURLEncoding.DecodeString(in.Value)
	if err != nil || in.Alg != "RSA-OAEP-256" {
		http.Error(w, `{"error":{"code":"BadParameter","message":"bad"}}`, http.StatusBadRequest)
		return
	}
	var out []byte
	switch p[3] {
	case "wrapkey":
		out, err = rsa.EncryptOAEP(sha256.New(), rand.Reader, &v.key.PublicKey, b, nil)
	case "unwrapkey":
		out, err = rsa.DecryptOAEP(sha256.New(), nil, v.key, b, nil)
	}
	if err != nil {
		http.Error(w, `{"error":{"code":"BadParameter","message":"bad"}}`, http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"kid": "https://" + r.Host + "/keys/hagane/v1", "value": base64.RawURLEncoding.EncodeToString(out)})
}

type fakeToken struct{}

func (fakeToken) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "fake-token", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

// TestAzure runs the Key Vault client against fakeVault: the challenge, the
// version kept with the wrap, the refusals; not Azure's service.
func TestAzure(t *testing.T) {
	t.Parallel()
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	fv := &fakeVault{key: rk}
	srv := httptest.NewTLSServer(fv)
	t.Cleanup(srv.Close)
	co := &azkeys.ClientOptions{DisableChallengeResourceVerification: true}
	co.Transport = srv.Client()
	co.Retry.MaxRetries = -1
	p := &Providers{Azure: AzureOptions{Credential: fakeToken{}, Client: co}}
	k, err := p.Open(ctx, Config{Provider: Azure, Key: srv.URL + "/keys/hagane"})
	if err != nil {
		t.Fatal(err)
	}
	conformance(t, k)
	if fv.authed.Load() == 0 {
		t.Fatal("never authenticated")
	}
	w, _ := k.Wrap(ctx, make([]byte, 32), nil)
	if !bytes.HasPrefix(w, []byte("\x02v1")) {
		t.Fatalf("the version isn't kept: %q", w[:4])
	}
	fv.disabled.Store(true)
	if _, err := k.Unwrap(ctx, w, nil); !errors.Is(err, ErrRefused) {
		t.Fatalf("disabled: %v", err)
	}
	fv.disabled.Store(false)
	gone, _ := p.Open(ctx, Config{Provider: Azure, Key: srv.URL + "/keys/other"})
	if _, err := gone.Wrap(ctx, make([]byte, 32), nil); !errors.Is(err, ErrRefused) {
		t.Fatalf("no such key: %v", err)
	}
}

// TestOpenBao runs against an OpenBao dev server (HAGANE_TEST_BAO_IMAGE
// overrides the image).
func TestOpenBao(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("needs Docker")
	}
	image := "openbao/openbao:2.4.4"
	if v := os.Getenv("HAGANE_TEST_BAO_IMAGE"); v != "" {
		image = v
	}
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{Started: true,
		ContainerRequest: testcontainers.ContainerRequest{
			Image: image, Cmd: []string{"server", "-dev", "-dev-root-token-id=root", "-dev-listen-address=0.0.0.0:8200"},
			ExposedPorts: []string{"8200/tcp"},
			WaitingFor:   wait.ForHTTP("/v1/sys/health").WithPort("8200/tcp").WithStartupTimeout(time.Minute),
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ctr.Terminate(ctx) })
	host, _ := ctr.Host(ctx)
	port, _ := ctr.MappedPort(ctx, "8200/tcp")
	addr := "http://" + net.JoinHostPort(host, port.Port())
	bao := func(method, path string, body any) {
		t.Helper()
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, addr+"/v1/"+path, bytes.NewReader(b))
		req.Header.Set("X-Vault-Token", "root")
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode/100 != 2 {
			t.Fatalf("%s %s: %v %v", method, path, resp, err)
		}
		_ = resp.Body.Close()
	}
	bao("POST", "sys/mounts/transit", map[string]any{"type": "transit"})
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("root\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := &Providers{BaoAddr: addr, BaoToken: secrets.FileToken(tokenFile)}
	if _, err := p.Open(ctx, Config{Provider: OpenBao, Key: "hagane-secrets"}); err == nil {
		t.Fatal("took the instance's own key")
	}
	k, err := p.Open(ctx, Config{Provider: OpenBao, Key: "acme"})
	if err != nil {
		t.Fatal(err)
	}
	conformance(t, k)
	w, _ := k.Wrap(ctx, make([]byte, 32), nil)
	// Deleting the key is revoking it.
	bao("POST", "transit/keys/acme/config", map[string]any{"deletion_allowed": true})
	bao("DELETE", "transit/keys/acme", nil)
	if _, err := k.Unwrap(ctx, w, nil); !errors.Is(err, ErrRefused) {
		t.Fatalf("deleted: %v", err)
	}
}
