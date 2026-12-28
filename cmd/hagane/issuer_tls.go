package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/hyperspike/hagane/internal/issuer"
)

// serveIssuerTLS serves the issuer's discovery document and JWKS, and
// nothing else, on HAGANE_ISSUER_LISTEN over TLS 1.3, when it is set: the
// address gitdb's routers fetch Hagane's keys from inside the cluster,
// where HAGANE_BASE_URL may not resolve (gitdb's issuer jwks_url, 0047).
// The keys decide whom every token names, so they aren't served in the
// clear: a forged JWKS would let its author push as anyone. The
// certificate is HAGANE_ISSUER_TLS_CERT and _KEY, or the AuthzProvider's
// (HAGANE_AUTHZ_TLS_CERT and _KEY), read again for each connection, so
// renewing it needs no restart.
func serveIssuerTLS(ctx context.Context, is *issuer.Issuer) error {
	addr := os.Getenv("HAGANE_ISSUER_LISTEN")
	if addr == "" {
		return nil
	}
	cert, key := os.Getenv("HAGANE_ISSUER_TLS_CERT"), os.Getenv("HAGANE_ISSUER_TLS_KEY")
	if cert == "" && key == "" {
		cert, key = os.Getenv("HAGANE_AUTHZ_TLS_CERT"), os.Getenv("HAGANE_AUTHZ_TLS_KEY")
	}
	mux := http.NewServeMux()
	is.Register(mux)
	if err := serveTLSHandler(ctx, addr, cert, key, mux); err != nil {
		return fmt.Errorf("HAGANE_ISSUER_LISTEN: %w", err)
	}
	return nil
}

// serveTLSHandler serves h on addr over TLS 1.3 with the certificate in
// certFile and keyFile, read for each new connection, until ctx ends.
func serveTLSHandler(ctx context.Context, addr, certFile, keyFile string, h http.Handler) error {
	if certFile == "" || keyFile == "" {
		return errors.New("needs a certificate: HAGANE_ISSUER_TLS_CERT and _KEY, or HAGANE_AUTHZ_TLS_CERT and _KEY")
	}
	load := func() (*tls.Certificate, error) {
		c, err := tls.LoadX509KeyPair(certFile, keyFile)
		return &c, err
	}
	if _, err := load(); err != nil {
		return err
	}
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 10 * time.Second, IdleTimeout: time.Minute,
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS13,
			GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return load() }}}
	go func() {
		if err := srv.ServeTLS(lis, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("issuer TLS listener", "addr", addr, "err", err)
		}
	}()
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	return nil
}
