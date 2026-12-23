package searchidx

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"
)

// TLSFiles are a node's identity among the others, as PEM files. The CA
// must be the search nodes' own: any certificate it signs may search every
// issue's ids. The certificate and key are read again for each new
// connection, so renewing them needs no restart; the CA's does.
type TLSFiles struct{ CA, Cert, Key string }

func (f TLSFiles) empty() bool { return f.CA == "" && f.Cert == "" && f.Key == "" }

func (f TLSFiles) configs() (server, client *tls.Config, err error) {
	pem, err := os.ReadFile(f.CA)
	if err != nil {
		return nil, nil, fmt.Errorf("searchidx: the nodes' CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, nil, fmt.Errorf("searchidx: no certificates in %s", f.CA)
	}
	load := func() (*tls.Certificate, error) {
		c, err := tls.LoadX509KeyPair(f.Cert, f.Key)
		return &c, err
	}
	if _, err := load(); err != nil {
		return nil, nil, fmt.Errorf("searchidx: the node's certificate: %w", err)
	}
	server = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return load() }}
	client = &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: pool,
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return load() }}
	return server, client, nil
}

var errCleartext = errors.New("searchidx: search nodes need TLS files to listen beyond loopback")

// transport is how nodes reach each other: gRPC over HTTP/2, in mutual TLS
// or, between nodes on one machine, in the clear.
func transport(c *tls.Config) *http.Transport {
	p := new(http.Protocols)
	if c != nil {
		p.SetHTTP2(true)
	} else {
		p.SetUnencryptedHTTP2(true)
	}
	return &http.Transport{Protocols: p, TLSClientConfig: c, TLSHandshakeTimeout: 2 * time.Second, IdleConnTimeout: time.Minute,
		DialContext: (&net.Dialer{Timeout: time.Second}).DialContext}
}

func loopback(a net.Addr) bool {
	t, ok := a.(*net.TCPAddr)
	return ok && t.IP.IsLoopback()
}
