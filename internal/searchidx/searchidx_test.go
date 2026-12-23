package searchidx

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	mrand "math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestParseText(t *testing.T) {
	for in, want := range map[string][][]term{
		"":                      nil,
		"a b":                   {{{"a", false}, {"b", false}}},
		`a "b c" -d`:            {{{"a", false}, {"b c", false}, {"d", true}}},
		`-"b c"`:                {{{"b c", true}}},
		"a b OR c":              {{{"a", false}, {"b", false}}, {{"c", false}}},
		"or a or":               {{{"a", false}}},
		`"or"`:                  {{{"or", false}}},
		`"unclosed phrase`:      {{{"unclosed phrase", false}}},
		`x"y z"`:                {{{"x", false}, {"y z", false}}},
		`- "" a`:                {{{"a", false}}},
		"nothing-matches-this ": {{{"nothing-matches-this", false}}},
	} {
		if got := parseText(in); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %v, want %v", in, got, want)
		}
	}
}

// ca signs certificates for a test's nodes.
type ca struct {
	t    *testing.T
	dir  string
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newCA(t *testing.T) ca {
	c := ca{t: t, dir: t.TempDir()}
	c.key, _ = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "search nodes"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &c.key.PublicKey, c.key)
	if err != nil {
		t.Fatal(err)
	}
	c.cert, _ = x509.ParseCertificate(der)
	c.write("ca.pem", "CERTIFICATE", der)
	return c
}

func (c ca) write(name, kind string, der []byte) string {
	p := filepath.Join(c.dir, name)
	if err := os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600); err != nil {
		c.t.Fatal(err)
	}
	return p
}

func (c ca) node() TLSFiles {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(2), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, c.cert, &key.PublicKey, c.key)
	if err != nil {
		c.t.Fatal(err)
	}
	k, _ := x509.MarshalECPrivateKey(key)
	return TLSFiles{CA: filepath.Join(c.dir, "ca.pem"), Cert: c.write("node.pem", "CERTIFICATE", der), Key: c.write("node.key", "EC PRIVATE KEY", k)}
}

// TestNodeTLS: a node answers another whose certificate its CA signed, and
// nobody else; beyond loopback it won't listen without TLS.
func TestNodeTLS(t *testing.T) {
	server, client, err := newCA(t).node().configs()
	if err != nil {
		t.Fatal(err)
	}
	_, stranger, err := newCA(t).node().configs()
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{TLSConfig: server, Protocols: new(http.Protocols), ReadHeaderTimeout: time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })}
	srv.Protocols.SetHTTP2(true)
	go func() { _ = srv.ServeTLS(l, "", "") }()
	defer func() { _ = srv.Close() }()
	get := func(c *tls.Config) error {
		r, err := (&http.Client{Transport: transport(c), Timeout: 5 * time.Second}).Get("https://" + l.Addr().String())
		if err == nil {
			_ = r.Body.Close()
			if r.ProtoMajor != 2 {
				t.Errorf("HTTP/%d", r.ProtoMajor)
			}
		}
		return err
	}
	if err := get(client); err != nil {
		t.Errorf("a node: %v", err)
	}
	stranger.RootCAs = client.RootCAs // trusts the server, but isn't trusted
	if get(stranger) == nil {
		t.Error("another CA's certificate was accepted")
	}
	if get(&tls.Config{RootCAs: client.RootCAs, MinVersion: tls.VersionTLS13}) == nil {
		t.Error("no certificate was accepted")
	}

	open, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = open.Close() }()
	if _, err := Start(context.Background(), Config{Dir: t.TempDir(), Name: "n", Listener: open}); !errors.Is(err, errCleartext) {
		t.Errorf("listening on every address without TLS: %v", err)
	}
}

// TestBalance: from any placement, nodes following takes and gives fill
// every replica they can and end within one of each other, and stay there.
func TestBalance(t *testing.T) {
	const shards, replicas = 8, 2
	for seed := range uint64(500) {
		rnd := mrand.New(mrand.NewPCG(seed, 1))
		names := []string{"a", "b", "c", "d", "e"}[:1+rnd.IntN(5)]
		var held [shards][replicas]string
		for s := range held {
			for r, i := range rnd.Perm(len(names) + 2)[:replicas] {
				if i < len(names) {
					held[s][r] = names[i]
				}
			}
		}
		see := func(me string) balance {
			b := balance{me: me, count: map[string]int{}, on: map[int32][]string{}, slots: shards * replicas}
			for _, id := range names {
				b.count[id] = 0
			}
			for s, on := range held {
				for _, id := range on {
					if id != "" {
						b.count[id]++
						b.on[int32(s)] = append(b.on[int32(s)], id)
					}
				}
			}
			return b
		}
		quiet := 0
		for turn := 0; quiet < 3*len(names); turn++ {
			if turn > 2000 {
				t.Fatalf("seed %d, %d nodes: still moving: %v", seed, len(names), held)
			}
			me, moved := names[rnd.IntN(len(names))], false
			if turn%2 == 0 { // so that a quiet spell covers every node
				me = names[(turn/2)%len(names)]
			}
			for _, s := range rnd.Perm(shards) {
				for r := range held[s] {
					if held[s][r] == "" && see(me).takes(int32(s)) {
						held[s][r], moved = me, true
					}
				}
			}
			for _, s := range rnd.Perm(shards) {
				if i := slices.Index(held[s][:], me); i >= 0 && held[s][1-i] != "" && see(me).gives(int32(s)) {
					held[s][i], moved = "", true
					break
				}
			}
			if quiet++; moved {
				quiet = 0
			}
		}
		b := see(names[0])
		lo, hi, sum := shards*replicas, 0, 0
		for _, c := range b.count {
			lo, hi, sum = min(lo, c), max(hi, c), sum+c
		}
		if sum != shards*min(replicas, len(names)) || hi-lo > 1 {
			t.Errorf("seed %d, %d nodes: ended at %v", seed, len(names), b.count)
		}
	}
}
