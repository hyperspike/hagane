// Package clientip finds a request's client address behind trusted
// proxies. Without trusted proxies the client is the peer. Behind them,
// X-Forwarded-For is read right to left, skipping trusted proxies' own
// addresses: the first address that isn't one is the client, since
// everything to its left was written by the client and proves nothing. A
// request from an untrusted peer is taken as it is, whatever headers it
// sends.
package clientip

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// Resolver knows which proxies are trusted.
type Resolver struct {
	trusted []netip.Prefix
}

// Parse reads a comma-separated list of trusted proxies, each a CIDR
// prefix or a single address (as HAGANE_TRUSTED_PROXIES). Empty trusts
// none.
func Parse(list string) (*Resolver, error) {
	r := &Resolver{}
	for _, f := range strings.Split(list, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		var p netip.Prefix
		var err error
		if strings.Contains(f, "/") {
			p, err = netip.ParsePrefix(f)
		} else {
			var a netip.Addr
			if a, err = netip.ParseAddr(f); err == nil {
				p = netip.PrefixFrom(a, a.BitLen())
			}
		}
		if err != nil {
			return nil, fmt.Errorf("clientip: trusted proxy %q: %w", f, err)
		}
		if p.Bits() == 0 {
			return nil, errors.New("clientip: trusting every address would let any client choose its address")
		}
		r.trusted = append(r.trusted, p.Masked())
	}
	return r, nil
}

func (r *Resolver) isTrusted(a netip.Addr) bool {
	a = a.Unmap()
	for _, p := range r.trusted {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

func parseAddr(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	if h, _, err := net.SplitHostPort(s); err == nil {
		s = h
	}
	s = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}
	return a.Unmap().WithZone(""), true
}

// Client is the client's address for request req, and whether it came
// from a forwarded header.
func (r *Resolver) Client(req *http.Request) (netip.Addr, bool) {
	peer, ok := parseAddr(req.RemoteAddr)
	if !ok || !r.isTrusted(peer) {
		return peer, false
	}
	var hops []string
	for _, h := range req.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(h, ",")...)
	}
	client := peer
	for i := len(hops) - 1; i >= 0; i-- {
		a, ok := parseAddr(hops[i])
		if !ok {
			// Garbage: what's left of it can't be trusted.
			break
		}
		client = a
		if !r.isTrusted(a) {
			break
		}
	}
	return client, client != peer
}

// Middleware sets each request's RemoteAddr to its client's address (port
// 0 when it came from a forwarded header), so everything after it sees the
// client and not the proxy.
func (r *Resolver) Middleware(next http.Handler) http.Handler {
	if len(r.trusted) == 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if a, fwd := r.Client(req); fwd {
			req = req.Clone(req.Context())
			req.RemoteAddr = netip.AddrPortFrom(a, 0).String()
		}
		next.ServeHTTP(w, req)
	})
}
