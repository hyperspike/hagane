// Package egress is the HTTP client Hagane uses for addresses its users
// configure (audit streams, SPIFFE bundle endpoints): a timeout, no
// redirects or proxy, and unless allowed no connections to private,
// loopback or link-local addresses. The check runs on the address
// actually dialled, so a name can't resolve its way past it.
package egress

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"syscall"
	"time"
)

// Client returns such a client.
func Client(allowPrivate bool, timeout time.Duration) *http.Client {
	if allowPrivate {
		return client(nil, timeout)
	}
	return client(Public, timeout)
}

// ClientAllowing returns such a client that also reaches the addresses in
// allow, such as a forge on the company's own network.
func ClientAllowing(allow []netip.Prefix, timeout time.Duration) *http.Client {
	return client(func(ip net.IP) bool {
		a, ok := netip.AddrFromSlice(ip)
		return Public(ip) || ok && slices.ContainsFunc(allow, func(p netip.Prefix) bool { return p.Contains(a.Unmap()) })
	}, timeout)
}

// client checks each address dialled with may; nil allows all.
func client(may func(net.IP) bool, timeout time.Duration) *http.Client {
	d := &net.Dialer{Timeout: 10 * time.Second}
	if may != nil {
		d.Control = func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			if ip := net.ParseIP(host); ip == nil || !may(ip) {
				return fmt.Errorf("egress: %s is not a public address", host)
			}
			return nil
		}
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = d.DialContext
	tr.Proxy = nil
	return &http.Client{Timeout: timeout, Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// Public says whether ip is an address on the public internet.
func Public(ip net.IP) bool {
	return !(ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() ||
		// 100.64.0.0/10, carrier-grade NAT, is as internal as 10/8.
		(ip.To4() != nil && ip.To4()[0] == 100 && ip.To4()[1]&0xc0 == 64))
}
