// Package geoip resolves an address to its network (ASN) and, where an
// enterprise has turned it on, its country and city, from MaxMind-format
// (.mmdb) files the operator provides (docs/design/security-signals.md
// §3.2). Hagane ships no database: DB-IP Lite and IPinfo Lite are free,
// MaxMind GeoLite2 needs a licence key.
//
// The files are reopened when they change on disk, so an operator (or the
// forge operator) replaces them in place, by rename, without a restart.
package geoip

import (
	"bufio"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oschwald/maxminddb-golang/v2"
)

// Info is what an address resolves to. Zero values are unknown.
type Info struct {
	ASN     int64
	ASNName string
	// Tags are the network's: hosting, vpn, tor.
	Tags    []string
	Country string // ISO 3166-1 alpha-2
	City    string // English name
	// Lat and Lon are the city's, at city level only, to 0.1 degree
	// (about 11 km): enough for a map and for impossible travel.
	Lat, Lon float64
	HasLoc   bool
}

// Config names the files. Every one is optional.
type Config struct {
	// ASN is an ASN database: GeoLite2-ASN, DB-IP ASN Lite, or IPinfo Lite
	// (which has the ASN and the country in one file).
	ASN string
	// Geo is a country or city database: GeoLite2-Country or -City, DB-IP
	// Country or City Lite, or IPinfo Lite.
	Geo string
	// Tags lists networks to tag, one "<asn> <tag>" a line (# comments),
	// tags hosting or vpn. Without it, the large clouds are tagged hosting.
	Tags string
	// TorExits lists Tor exit addresses, one a line.
	TorExits string
	// Check is how often the files are looked at for changes (default 1m).
	Check time.Duration
}

// ConfigFromEnv reads HAGANE_ASN_DB, HAGANE_GEO_DB, HAGANE_ASN_TAGS and
// HAGANE_TOR_EXITS.
func ConfigFromEnv() Config {
	return Config{ASN: os.Getenv("HAGANE_ASN_DB"), Geo: os.Getenv("HAGANE_GEO_DB"), Tags: os.Getenv("HAGANE_ASN_TAGS"),
		TorExits: os.Getenv("HAGANE_TOR_EXITS")}
}

// DefaultTags are the large clouds' networks, tagged hosting: a token used
// from one of them is used by a machine, not a person at a desk.
var DefaultTags = map[int64][]string{
	16509: {"hosting"}, 14618: {"hosting"}, // Amazon
	15169: {"hosting"}, 396982: {"hosting"}, // Google
	8075:  {"hosting"}, // Microsoft
	31898: {"hosting"}, // Oracle
	45102: {"hosting"}, // Alibaba
	14061: {"hosting"}, // DigitalOcean
	24940: {"hosting"}, // Hetzner
	16276: {"hosting"}, // OVH
	63949: {"hosting"}, // Akamai (Linode)
	20473: {"hosting"}, // Vultr
	13335: {"hosting"}, // Cloudflare
}

// Resolver looks addresses up. The zero value, and nil, resolve nothing.
type Resolver struct {
	cfg  Config
	asn  file
	geo  file
	tags atomic.Pointer[map[int64][]string]
	tor  atomic.Pointer[map[netip.Addr]bool]

	mu      sync.Mutex
	tagsAt  time.Time
	torAt   time.Time
	stopped chan struct{}
}

type file struct {
	path string
	r    atomic.Pointer[maxminddb.Reader]
	at   time.Time // the opened file's modification time
}

// Open opens cfg's files. A file that doesn't open is an error: an operator
// who names one means it to work.
func Open(cfg Config) (*Resolver, error) {
	if cfg.Check <= 0 {
		cfg.Check = time.Minute
	}
	g := &Resolver{cfg: cfg, asn: file{path: cfg.ASN}, geo: file{path: cfg.Geo}, stopped: make(chan struct{})}
	t := DefaultTags
	g.tags.Store(&t)
	empty := map[netip.Addr]bool{}
	g.tor.Store(&empty)
	var errs []error
	for _, f := range []*file{&g.asn, &g.geo} {
		if f.path != "" {
			errs = append(errs, f.reload(true))
		}
	}
	errs = append(errs, g.reloadLists(true))
	if err := errors.Join(errs...); err != nil {
		g.Close()
		return nil, err
	}
	go g.watch()
	return g, nil
}

// Enabled says whether g has an ASN database. Without one, rules that key
// on networks fall back to the address's prefix (§3.2).
func (g *Resolver) Enabled() bool { return g != nil && g.asn.r.Load() != nil }

// HasGeo says whether g can resolve countries.
func (g *Resolver) HasGeo() bool { return g != nil && g.geo.r.Load() != nil }

// Close stops watching and closes the files.
func (g *Resolver) Close() {
	if g == nil {
		return
	}
	select {
	case <-g.stopped:
	default:
		close(g.stopped)
	}
	for _, f := range []*file{&g.asn, &g.geo} {
		if r := f.r.Swap(nil); r != nil {
			_ = r.Close()
		}
	}
}

func (f *file) reload(must bool) error {
	st, err := os.Stat(f.path)
	if err != nil {
		if must {
			return fmt.Errorf("geoip: %s: %w", f.path, err)
		}
		return nil
	}
	if !must && st.ModTime().Equal(f.at) {
		return nil
	}
	r, err := maxminddb.Open(f.path)
	if err != nil {
		if must {
			return fmt.Errorf("geoip: %s: %w", f.path, err)
		}
		slog.Warn("geoip: a changed file doesn't open; keeping the old one", "file", f.path, "err", err)
		return nil
	}
	f.at = st.ModTime()
	if old := f.r.Swap(r); old != nil {
		// Lookups in flight may still hold it: close it once they're done.
		time.AfterFunc(time.Minute, func() { _ = old.Close() })
		slog.Info("geoip: reopened", "file", f.path)
	}
	return nil
}

func (g *Resolver) reloadLists(must bool) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	var errs []error
	if g.cfg.Tags != "" {
		if st, err := os.Stat(g.cfg.Tags); err != nil {
			errs = append(errs, err)
		} else if must || !st.ModTime().Equal(g.tagsAt) {
			t, err := readTags(g.cfg.Tags)
			if err == nil {
				g.tags.Store(&t)
				g.tagsAt = st.ModTime()
			}
			errs = append(errs, err)
		}
	}
	if g.cfg.TorExits != "" {
		if st, err := os.Stat(g.cfg.TorExits); err != nil {
			errs = append(errs, err)
		} else if must || !st.ModTime().Equal(g.torAt) {
			t, err := readTor(g.cfg.TorExits)
			if err == nil {
				g.tor.Store(&t)
				g.torAt = st.ModTime()
			}
			errs = append(errs, err)
		}
	}
	err := errors.Join(errs...)
	if err != nil && !must {
		slog.Warn("geoip: a changed list doesn't read; keeping the old one", "err", err)
		return nil
	}
	return err
}

func (g *Resolver) watch() {
	t := time.NewTicker(g.cfg.Check)
	defer t.Stop()
	for {
		select {
		case <-g.stopped:
			return
		case <-t.C:
			for _, f := range []*file{&g.asn, &g.geo} {
				if f.path != "" {
					_ = f.reload(false)
				}
			}
			_ = g.reloadLists(false)
		}
	}
}

func readTags(path string) (map[int64][]string, error) {
	f, err := os.Open(path) // #nosec G304 -- the operator's GeoIP list file
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[int64][]string{}
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line, _, _ := strings.Cut(sc.Text(), "#")
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 2 || (fields[1] != "hosting" && fields[1] != "vpn") {
			return nil, fmt.Errorf("geoip: %s:%d: want \"<asn> hosting|vpn\"", path, n)
		}
		asn, err := strconv.ParseInt(strings.TrimPrefix(strings.ToUpper(fields[0]), "AS"), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("geoip: %s:%d: %w", path, n, err)
		}
		out[asn] = append(out[asn], fields[1])
	}
	return out, sc.Err()
}

func readTor(path string) (map[netip.Addr]bool, error) {
	f, err := os.Open(path) // #nosec G304 -- the operator's GeoIP list file
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[netip.Addr]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		// The Tor Project's exit list has "ExitAddress <ip> <time>" lines.
		if rest, ok := strings.CutPrefix(line, "ExitAddress "); ok {
			line, _, _ = strings.Cut(rest, " ")
		}
		if a, err := netip.ParseAddr(line); err == nil {
			out[a.Unmap()] = true
		}
	}
	return out, sc.Err()
}

// record holds the fields of every supported layout: MaxMind's and
// DB-IP's (autonomous_system_*, country.iso_code, city.names), and
// IPinfo Lite's (asn "AS123", as_name, country_code).
type record struct {
	ASN     uint32 `maxminddb:"autonomous_system_number"`
	ASNName string `maxminddb:"autonomous_system_organization"`
	Country struct {
		ISOCode string `maxminddb:"iso_code"`
	} `maxminddb:"country"`
	City struct {
		Names map[string]string `maxminddb:"names"`
	} `maxminddb:"city"`
	Location struct {
		Lat *float64 `maxminddb:"latitude"`
		Lon *float64 `maxminddb:"longitude"`
	} `maxminddb:"location"`
	IPinfoASN     string `maxminddb:"asn"`
	IPinfoASName  string `maxminddb:"as_name"`
	IPinfoCountry string `maxminddb:"country_code"`
}

func (r *record) asn() (int64, string) {
	if r.ASN != 0 {
		return int64(r.ASN), r.ASNName
	}
	if n, err := strconv.ParseInt(strings.TrimPrefix(r.IPinfoASN, "AS"), 10, 64); err == nil {
		return n, r.IPinfoASName
	}
	return 0, ""
}

func (r *record) country() string {
	if r.Country.ISOCode != "" {
		return r.Country.ISOCode
	}
	return r.IPinfoCountry
}

func lookup(f *file, a netip.Addr) (record, bool) {
	var rec record
	r := f.r.Load()
	if r == nil {
		return rec, false
	}
	if err := r.Lookup(a).Decode(&rec); err != nil {
		return rec, false
	}
	return rec, true
}

// Level is how much of an address's place an enterprise keeps.
type Level string

const (
	GeoOff     Level = "off"
	GeoCountry Level = "country"
	GeoCity    Level = "city"
)

// Lookup resolves ip. The network is always resolved when there is an ASN
// file; country and city only at their level, so that with geo off they
// are never stored (§3.2).
func (g *Resolver) Lookup(ip string, level Level) Info {
	var info Info
	if g == nil || ip == "" {
		return info
	}
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return info
	}
	a = a.Unmap()
	if rec, ok := lookup(&g.asn, a); ok {
		info.ASN, info.ASNName = rec.asn()
		if info.ASN != 0 {
			info.Tags = append(info.Tags, (*g.tags.Load())[info.ASN]...)
		}
	}
	if (*g.tor.Load())[a] {
		info.Tags = append(info.Tags, "tor")
	}
	if level == GeoCountry || level == GeoCity {
		rec, ok := lookup(&g.geo, a)
		if !ok && g.geo.r.Load() == nil {
			// IPinfo Lite has the country in the ASN file.
			rec, ok = lookup(&g.asn, a)
		}
		if ok {
			info.Country = rec.country()
			if level == GeoCity {
				info.City = rec.City.Names["en"]
				if rec.Location.Lat != nil && rec.Location.Lon != nil {
					info.Lat, info.Lon, info.HasLoc = tenth(*rec.Location.Lat), tenth(*rec.Location.Lon), true
				}
			}
		}
	}
	return info
}

func tenth(v float64) float64 { return math.Round(v*10) / 10 }

// Network is the address's network for sightings (§3.1): /24 for IPv4,
// /48 for IPv6. "" for an address that doesn't parse.
func Network(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ""
	}
	a = a.Unmap()
	bits := 48
	if a.Is4() {
		bits = 24
	}
	p, err := a.Prefix(bits)
	if err != nil {
		return ""
	}
	return p.String()
}

// UAFamily is a user agent's family for sightings: its product and major
// version (git/2, Go-http-client/1, curl/8), or a browser's name and major
// version (Firefox/133, Chrome/131, Safari/18), or an SSH client's
// software and major version from its version string (OpenSSH/9 for
// "SSH-2.0-OpenSSH_9.6p1 Ubuntu-3", Go for "SSH-2.0-Go"). "" for none.
func UAFamily(ua string) string {
	ua = strings.TrimSpace(ua)
	if ua == "" {
		return ""
	}
	if rest, ok := strings.CutPrefix(ua, "SSH-"); ok {
		// RFC 4253 §4.2: SSH-protoversion-softwareversion SP comments.
		_, sw, _ := strings.Cut(rest, "-")
		sw, _, _ = strings.Cut(sw, " ")
		if i := strings.LastIndexByte(sw, '_'); i > 0 {
			return truncate(sw[:i], 40) + "/" + major(sw[i+1:])
		}
		if sw == "" {
			return "ssh"
		}
		return truncate(sw, 40)
	}
	if strings.HasPrefix(ua, "Mozilla/") {
		for _, b := range []string{"Edg/", "OPR/", "Firefox/", "Chrome/", "Version/"} {
			if i := strings.Index(ua, b); i >= 0 {
				name := strings.TrimSuffix(b, "/")
				switch name {
				case "Edg":
					name = "Edge"
				case "OPR":
					name = "Opera"
				case "Version":
					name = "Safari"
				}
				return name + "/" + major(ua[i+len(b):])
			}
		}
		return "browser"
	}
	product, _, _ := strings.Cut(ua, " ")
	name, version, ok := strings.Cut(product, "/")
	if !ok {
		return truncate(name, 40)
	}
	return truncate(name, 40) + "/" + major(version)
}

func major(v string) string {
	end := strings.IndexFunc(v, func(r rune) bool { return r < '0' || r > '9' })
	if end < 0 {
		end = len(v)
	}
	if end == 0 {
		return "?"
	}
	return v[:end]
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
