// Package geoiptest writes small .mmdb files for tests: an ASN database in
// MaxMind's layout, a city database, and an IPinfo Lite one.
package geoiptest

import (
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/maxmind/mmdbwriter"
	"github.com/maxmind/mmdbwriter/mmdbtype"
)

// Network is one network's record.
type Network struct {
	CIDR    string
	ASN     uint32
	ASNName string
	Country string
	City    string
	// Lat and Lon are the city's location, written when either isn't 0.
	Lat, Lon float64
}

// Write writes nets to a database of kind (asn, city or ipinfo) in t's
// temporary directory and returns its path. Test networks are reserved
// (TEST-NET, documentation prefixes), so reserved networks are allowed.
func Write(t testing.TB, kind string, nets ...Network) string {
	t.Helper()
	tree, err := mmdbwriter.New(mmdbwriter.Options{DatabaseType: "Hagane-Test-" + kind, IncludeReservedNetworks: true,
		DisableIPv4Aliasing: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nets {
		_, ipn, err := net.ParseCIDR(n.CIDR)
		if err != nil {
			t.Fatal(err)
		}
		m := mmdbtype.Map{}
		switch kind {
		case "asn":
			m["autonomous_system_number"] = mmdbtype.Uint32(n.ASN)
			m["autonomous_system_organization"] = mmdbtype.String(n.ASNName)
		case "city":
			m["country"] = mmdbtype.Map{"iso_code": mmdbtype.String(n.Country)}
			m["city"] = mmdbtype.Map{"names": mmdbtype.Map{"en": mmdbtype.String(n.City)}}
			if n.Lat != 0 || n.Lon != 0 {
				m["location"] = mmdbtype.Map{"latitude": mmdbtype.Float64(n.Lat), "longitude": mmdbtype.Float64(n.Lon)}
			}
		case "ipinfo":
			m["asn"] = mmdbtype.String("AS" + itoa(n.ASN))
			m["as_name"] = mmdbtype.String(n.ASNName)
			m["country_code"] = mmdbtype.String(n.Country)
		}
		if err := tree.Insert(ipn, m); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), kind+".mmdb")
	f, err := os.Create(path) // #nosec G304 -- a file in the test's own temporary directory
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tree.WriteTo(f); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func itoa(n uint32) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}
