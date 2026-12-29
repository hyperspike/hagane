package geoip_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/geoip"
	"github.com/hyperspike/hagane/internal/geoip/geoiptest"
)

func TestLookup(t *testing.T) {
	asn := geoiptest.Write(t, "asn",
		geoiptest.Network{CIDR: "203.0.113.0/24", ASN: 64500, ASNName: "Example Net"},
		geoiptest.Network{CIDR: "198.51.100.0/24", ASN: 16509, ASNName: "AMAZON-02"},
		geoiptest.Network{CIDR: "2001:db8::/32", ASN: 64501, ASNName: "Example Six"})
	city := geoiptest.Write(t, "city", geoiptest.Network{CIDR: "203.0.113.0/24", Country: "NL", City: "Amsterdam"})
	tor := filepath.Join(t.TempDir(), "tor")
	if err := os.WriteFile(tor, []byte("ExitNode X\nExitAddress 203.0.113.66 2026-12-24 00:00:00\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	g, err := geoip.Open(geoip.Config{ASN: asn, Geo: city, TorExits: tor})
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	if !g.Enabled() || !g.HasGeo() {
		t.Fatal("not enabled")
	}

	for _, c := range []struct {
		ip    string
		level geoip.Level
		want  geoip.Info
	}{
		{"203.0.113.9", geoip.GeoOff, geoip.Info{ASN: 64500, ASNName: "Example Net"}},
		{"203.0.113.9", geoip.GeoCountry, geoip.Info{ASN: 64500, ASNName: "Example Net", Country: "NL"}},
		{"203.0.113.9", geoip.GeoCity, geoip.Info{ASN: 64500, ASNName: "Example Net", Country: "NL", City: "Amsterdam"}},
		{"::ffff:203.0.113.9", geoip.GeoOff, geoip.Info{ASN: 64500, ASNName: "Example Net"}},
		{"198.51.100.7", geoip.GeoCity, geoip.Info{ASN: 16509, ASNName: "AMAZON-02", Tags: []string{"hosting"}}},
		{"203.0.113.66", geoip.GeoOff, geoip.Info{ASN: 64500, ASNName: "Example Net", Tags: []string{"tor"}}},
		{"2001:db8::1", geoip.GeoOff, geoip.Info{ASN: 64501, ASNName: "Example Six"}},
		{"192.0.2.1", geoip.GeoCity, geoip.Info{}},
		{"not an ip", geoip.GeoCity, geoip.Info{}},
	} {
		if got := g.Lookup(c.ip, c.level); got.ASN != c.want.ASN || got.ASNName != c.want.ASNName || got.Country != c.want.Country ||
			got.City != c.want.City || !slices.Equal(got.Tags, c.want.Tags) {
			t.Errorf("%s at %s: %+v, want %+v", c.ip, c.level, got, c.want)
		}
	}
	var none *geoip.Resolver
	if got := none.Lookup("203.0.113.9", geoip.GeoCity); got.ASN != 0 || got.Country != "" || none.Enabled() {
		t.Error("a nil resolver resolves")
	}
}

func TestIPinfoAndReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lite.mmdb")
	first := geoiptest.Write(t, "ipinfo", geoiptest.Network{CIDR: "203.0.113.0/24", ASN: 64500, ASNName: "Old", Country: "DE"})
	if err := os.Rename(first, path); err != nil {
		t.Fatal(err)
	}
	tags := filepath.Join(dir, "tags")
	if err := os.WriteFile(tags, []byte("# ours\nAS64500 vpn\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	g, err := geoip.Open(geoip.Config{ASN: path, Tags: tags, Check: 20 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	if got := g.Lookup("203.0.113.1", geoip.GeoCountry); got.ASN != 64500 || got.ASNName != "Old" || got.Country != "DE" ||
		!slices.Equal(got.Tags, []string{"vpn"}) {
		t.Fatalf("ipinfo %+v", got)
	}
	// Replaced by rename, as an updater does: the new file is used.
	next := geoiptest.Write(t, "ipinfo", geoiptest.Network{CIDR: "203.0.113.0/24", ASN: 64502, ASNName: "New", Country: "FR"})
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(next, later, later); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for g.Lookup("203.0.113.1", geoip.GeoOff).ASN != 64502 {
		if time.Now().After(deadline) {
			t.Fatal("the new file wasn't used")
		}
		time.Sleep(20 * time.Millisecond)
	}

	if _, err := geoip.Open(geoip.Config{ASN: filepath.Join(dir, "missing.mmdb")}); err == nil {
		t.Error("a missing file opened")
	}
	if err := os.WriteFile(tags, []byte("64500 evil\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := geoip.Open(geoip.Config{Tags: tags}); err == nil {
		t.Error("a bad tag read")
	}
}

func TestNetworkAndUA(t *testing.T) {
	for ip, want := range map[string]string{"203.0.113.9": "203.0.113.0/24", "::ffff:203.0.113.9": "203.0.113.0/24",
		"2001:db8:1:2::5": "2001:db8:1::/48", "nope": ""} {
		if got := geoip.Network(ip); got != want {
			t.Errorf("network %s: %s", ip, got)
		}
	}
	for ua, want := range map[string]string{
		"git/2.47.1":                 "git/2",
		"git/2.47.1 (Apple Git-154)": "git/2",
		"Go-http-client/1.1":         "Go-http-client/1",
		"curl/8.7.1":                 "curl/8",
		"":                           "",
		"weird":                      "weird",
		"SSH-2.0-OpenSSH_9.6p1 Ubuntu-3ubuntu13.5": "OpenSSH/9",
		"SSH-2.0-OpenSSH_for_Windows_9.5":          "OpenSSH_for_Windows/9",
		"SSH-2.0-Go":                               "Go",
		"SSH-2.0-libssh_0.10.6":                    "libssh/0",
		"Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0":                                             "Firefox/133",
		"Mozilla/5.0 (Windows NT 10.0) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36":                "Chrome/131",
		"Mozilla/5.0 (Windows NT 10.0) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36 Edg/131.0.0":    "Edge/131",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 14_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Safari/605.1.15": "Safari/18",
	} {
		if got := geoip.UAFamily(ua); got != want {
			t.Errorf("ua %q: %q, want %q", ua, got, want)
		}
	}
}
