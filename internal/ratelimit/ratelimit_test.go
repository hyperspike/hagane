package ratelimit

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"github.com/valkey-io/valkey-go"

	"github.com/hyperspike/hagane/internal/cache"
)

var small = map[Class]Budget{User: {PerHour: 3600, Burst: 10}} // one a second

// A bucket starts full, empties by cost, refills with time, and never
// holds more than its burst.
func TestMemoryBucket(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	l := New(nil).WithBudgets(small)
	l.now = func() time.Time { return now }
	ctx := context.Background()
	for i := range 2 {
		if r := l.Take(ctx, User, "alice", WriteCost); !r.Allowed {
			t.Fatalf("write %d refused with a full bucket", i)
		}
	}
	r := l.Take(ctx, User, "alice", 1)
	if r.Allowed || r.Remaining != 0 || r.RetryAfter != time.Second {
		t.Fatalf("an empty bucket: %+v, want refused, 0 left, retry in 1s", r)
	}
	if r := l.Take(ctx, User, "bob", 1); !r.Allowed || r.Remaining != 9 {
		t.Fatalf("bob's bucket is his own: %+v", r)
	}
	now = now.Add(3 * time.Second)
	if r := l.Take(ctx, User, "alice", 1); !r.Allowed || r.Remaining != 2 {
		t.Fatalf("3s later: %+v, want 2 left", r)
	}
	now = now.Add(time.Hour)
	if r := l.Take(ctx, User, "alice", 0); r.Remaining != 10 || !r.Reset.Equal(now) {
		t.Fatalf("an hour later: %+v, want full (10), full now", r)
	}
	if r := l.Take(ctx, Agent, "x", 1); !r.Allowed {
		t.Fatal("a class without a budget is refused")
	}
}

// startValkey runs Valkey in Docker, with args, and is its address.
func startValkey(t *testing.T, args []string, files map[string]string) string {
	t.Helper()
	if os.Getenv("HAGANE_TEST_NO_DOCKER") != "" {
		t.Skip("no Docker")
	}
	req := testcontainers.ContainerRequest{
		Image: "valkey/valkey:8.1-alpine", ExposedPorts: []string{"6379/tcp"},
		Cmd:        append([]string{"valkey-server"}, args...),
		WaitingFor: wait.ForLog("Ready to accept connections").WithStartupTimeout(60 * time.Second),
	}
	for host, ctr := range files {
		req.Files = append(req.Files, testcontainers.ContainerFile{HostFilePath: host, ContainerFilePath: ctr, FileMode: 0o644})
	}
	ctx := context.Background()
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{ContainerRequest: req, Started: true})
	if err != nil {
		t.Fatalf("valkey: %v", err)
	}
	t.Cleanup(func() { _ = c.Terminate(context.Background()) })
	ep, err := c.PortEndpoint(ctx, "6379/tcp", "")
	if err != nil {
		t.Fatal(err)
	}
	return ep
}

// shared checks two limiters sharing c's buckets spend one budget.
func shared(t *testing.T, c *cache.Cache) {
	t.Helper()
	ctx := context.Background()
	a, b := New(c).WithBudgets(small), New(c).WithBudgets(small)
	id := t.Name()
	for i := range 5 {
		if r := a.Take(ctx, User, id, 1); !r.Allowed {
			t.Fatalf("take %d refused", i)
		}
		if r := b.Take(ctx, User, id, 1); !r.Allowed {
			t.Fatalf("take %d on the other refused", i)
		}
	}
	r := a.Take(ctx, User, id, 1)
	if r.Allowed {
		t.Fatalf("11th take across both: %+v, want refused", r)
	}
	if r.RetryAfter <= 0 || r.RetryAfter > time.Second {
		t.Errorf("retry after %v, want under a second", r.RetryAfter)
	}
	// The key expires once the bucket would be full again.
	ttl, err := c.Client.Do(ctx, c.Client.B().Pttl().Key("hagane:rl:user:"+id).Build()).AsInt64()
	if err != nil || ttl <= 0 || ttl > 10_000 {
		t.Errorf("the bucket's key expires in %dms (%v), want within 10s", ttl, err)
	}
}

func TestValkey(t *testing.T) {
	addr := startValkey(t, nil, nil)
	c, err := cache.Open(context.Background(), cache.Config{URL: "valkey://" + addr})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	shared(t, c)
	settingsShared(t, c)
}

// A cluster (one node holding every slot) is found and used as one.
func TestValkeyCluster(t *testing.T) {
	addr := startValkey(t, []string{"--cluster-enabled", "yes", "--cluster-config-file", "/tmp/nodes.conf"}, nil)
	ctx := context.Background()
	opt, _ := cache.Options(cache.Config{URL: "valkey://" + addr})
	opt.ForceSingleClient = true
	one, err := valkeyClient(opt)
	if err != nil {
		t.Fatal(err)
	}
	if err := one.Do(ctx, one.B().ClusterAddslotsrange().StartSlotEndSlot().StartSlotEndSlot(0, 16383).Build()).Error(); err != nil {
		t.Fatal(err)
	}
	for i := 0; ; i++ {
		info, _ := one.Do(ctx, one.B().ClusterInfo().Build()).ToString()
		if strings.Contains(info, "cluster_state:ok") {
			break
		}
		if i > 100 {
			t.Fatalf("cluster not ok: %s", info)
		}
		time.Sleep(100 * time.Millisecond)
	}
	one.Close()
	// The node announces its container address, which the host can't
	// reach: map it to the published one.
	opt, _ = cache.Options(cache.Config{URL: "valkey://" + addr})
	opt.DialCtxFn = func(ctx context.Context, _ string, d *net.Dialer, _ *tls.Config) (net.Conn, error) {
		return d.DialContext(ctx, "tcp", addr)
	}
	cl, err := valkeyClient(opt)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cl.Nodes()[addr]; !ok && len(cl.Nodes()) == 0 {
		t.Fatal("no cluster nodes")
	}
	c := &cache.Cache{Client: cl}
	defer c.Close()
	if mode, _ := cl.Do(ctx, cl.B().Info().Section("cluster").Build()).ToString(); !strings.Contains(mode, "cluster_enabled:1") {
		t.Fatalf("not a cluster: %s", mode)
	}
	shared(t, c)
}

// Over TLS with a private CA and a client certificate, as valkeys://.
func TestValkeyTLS(t *testing.T) {
	dir := t.TempDir()
	ca, caKey := newCert(t, dir, "ca", nil, nil, true)
	newCert(t, dir, "server", ca, caKey, false)
	newCert(t, dir, "client", ca, caKey, false)
	files := map[string]string{}
	for _, f := range []string{"ca.pem", "server.pem", "server-key.pem"} {
		files[filepath.Join(dir, f)] = "/tls/" + f
	}
	addr := startValkey(t, []string{"--port", "0", "--tls-port", "6379", "--tls-cert-file", "/tls/server.pem",
		"--tls-key-file", "/tls/server-key.pem", "--tls-ca-cert-file", "/tls/ca.pem", "--tls-auth-clients", "yes"}, files)
	host, port, _ := net.SplitHostPort(addr)
	if host != "localhost" && host != "127.0.0.1" {
		t.Skipf("valkey at %s, not on this host's name the certificate has", host)
	}
	c, err := cache.Open(context.Background(), cache.Config{URL: "valkeys://localhost:" + port,
		CAFile: filepath.Join(dir, "ca.pem"), CertFile: filepath.Join(dir, "client.pem"), KeyFile: filepath.Join(dir, "client-key.pem")})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	shared(t, c)
	// Without the client certificate the server refuses.
	if _, err := cache.Open(context.Background(), cache.Config{URL: "valkeys://localhost:" + port, CAFile: filepath.Join(dir, "ca.pem")}); err == nil {
		t.Error("connected without a client certificate")
	}
}

// When Valkey stops answering, each process counts in its own buckets.
func TestValkeyDown(t *testing.T) {
	addr := startValkey(t, nil, nil)
	c, err := cache.Open(context.Background(), cache.Config{URL: "valkey://" + addr})
	if err != nil {
		t.Fatal(err)
	}
	l := New(c).WithBudgets(small)
	c.Close()
	ctx := context.Background()
	for i := range 10 {
		if r := l.Take(ctx, User, "alice", 1); !r.Allowed {
			t.Fatalf("take %d refused", i)
		}
	}
	if r := l.Take(ctx, User, "alice", 1); r.Allowed {
		t.Fatal("the fallback doesn't limit")
	}
}

func newCert(t *testing.T, dir, name string, ca *x509.Certificate, caKey *ecdsa.PrivateKey, isCA bool) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		KeyUsage:    x509.KeyUsageDigitalSignature, DNSNames: []string{"localhost"},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}
	if isCA {
		tmpl.IsCA, tmpl.BasicConstraintsValid, tmpl.KeyUsage = true, true, x509.KeyUsageCertSign
		ca, caKey = tmpl, key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certFile := filepath.Join(dir, name+".pem")
	if name == "ca" {
		certFile = filepath.Join(dir, "ca.pem")
	}
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+"-key.pem"), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o644); err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	return cert, key
}

func valkeyClient(opt valkey.ClientOption) (valkey.Client, error) { return valkey.NewClient(opt) }

// A principal's refusals are counted in windows: the first begins one, and
// says how many the window before had.
func TestRefused(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	l := New(nil)
	l.now = func() time.Time { return now }
	ctx := context.Background()
	if first, before := l.Refused(ctx, User, "a"); !first || before != 0 {
		t.Fatalf("the first: %v %d", first, before)
	}
	for range 4 {
		if first, _ := l.Refused(ctx, User, "a"); first {
			t.Fatal("a refusal in the window begins another")
		}
	}
	now = now.Add(RefusalWindow)
	if first, before := l.Refused(ctx, User, "a"); !first || before != 5 {
		t.Fatalf("an hour later: %v %d, want a new window after 5", first, before)
	}
}

func TestValkeyRefused(t *testing.T) {
	addr := startValkey(t, nil, nil)
	c, err := cache.Open(context.Background(), cache.Config{URL: "valkey://" + addr})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	a, b := New(c), New(c)
	ctx := context.Background()
	if first, _ := a.Refused(ctx, Bot, "x"); !first {
		t.Fatal("the first isn't")
	}
	if first, _ := b.Refused(ctx, Bot, "x"); first {
		t.Fatal("another process's refusal begins a window of its own")
	}
}

// A change to the settings, told by one process, is seen by another.
func settingsShared(t *testing.T, c *cache.Cache) {
	t.Helper()
	ctx := context.Background()
	a, b := New(c), New(c)
	v0, ok := b.SettingsVersion(ctx)
	if !ok {
		t.Fatal("no settings version with Valkey")
	}
	a.SettingsChanged(ctx)
	if v, ok := b.SettingsVersion(ctx); !ok || v != v0+1 {
		t.Fatalf("after a change: version %d (%v), want %d", v, ok, v0+1)
	}
}

// Without Valkey there is no settings version, and telling of a change
// does nothing.
func TestSettingsVersionWithoutValkey(t *testing.T) {
	ctx := context.Background()
	for _, l := range []*Limiter{nil, New(nil)} {
		l.SettingsChanged(ctx)
		if _, ok := l.SettingsVersion(ctx); ok {
			t.Fatal("a settings version without Valkey")
		}
	}
}
