package advisory

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// OSV records (https://ossf.github.io/osv-schema/), normalized to the
// names Codeboard's dependency nodes use: an affected package of an
// ecosystem we extract is kept, others are dropped. Summaries and details
// are third-party text.

const (
	maxRecordBytes = 4 << 20
	maxZipEntries  = 2_000_000
	maxSummary     = 2000
	maxDetails     = 20000
	maxSymbols     = 500
)

// Advisory is one OSV record, as stored.
type Advisory struct {
	ID        string
	Modified  time.Time
	Published *time.Time
	Withdrawn *time.Time
	Aliases   []string
	Summary   string
	Details   string
	// Severity are the CVSS vectors (or other scores) as given, by type.
	Severity []Severity
	// DatabaseSeverity is the database's own label where it has one
	// (GHSA: LOW, MODERATE, HIGH, CRITICAL).
	DatabaseSeverity string
	Affected         []Affected
	Raw              json.RawMessage
}

// Severity is an OSV severity entry.
type Severity struct {
	Type  string `json:"type"`
	Score string `json:"score"`
}

// Affected is one affected package.
type Affected struct {
	Ecosystem, Package string
	Ranges             []Range
	Versions           []string
	// Symbols name the vulnerable declarations, where the record does, in
	// the form a dependency graph's nodes answer to: Go "dir::Func" (the
	// package's directory in the module, "." for its root), Rust the
	// qualified path ("smallvec::SmallVec::insert_many").
	Symbols []string
}

// Range is an OSV range: SEMVER or ECOSYSTEM (GIT ranges are dropped).
type Range struct {
	Type   string  `json:"type"`
	Events []Event `json:"events"`
}

// Event is one range event: introduced, fixed, last_affected or limit.
type Event struct {
	Kind    string `json:"kind"`
	Version string `json:"version"`
}

type osvRecord struct {
	ID        string     `json:"id"`
	Modified  string     `json:"modified"`
	Published string     `json:"published"`
	Withdrawn string     `json:"withdrawn"`
	Aliases   []string   `json:"aliases"`
	Summary   string     `json:"summary"`
	Details   string     `json:"details"`
	Severity  []Severity `json:"severity"`
	Affected  []struct {
		Package struct {
			Ecosystem string `json:"ecosystem"`
			Name      string `json:"name"`
		} `json:"package"`
		Ranges []struct {
			Type   string              `json:"type"`
			Events []map[string]string `json:"events"`
		} `json:"ranges"`
		Versions          []string        `json:"versions"`
		EcosystemSpecific json.RawMessage `json:"ecosystem_specific"`
	} `json:"affected"`
	DatabaseSpecific struct {
		Severity string `json:"severity"`
	} `json:"database_specific"`
}

var (
	osvID       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	pypiSep     = regexp.MustCompile(`[-_.]+`)
	errNotOurs  = errors.New("no affected package of an ecosystem Codeboard extracts")
	eventKinds  = []string{"introduced", "fixed", "last_affected", "limit"}
	maxNameLen  = 1024
	maxVersions = 5000
)

// ErrInvalid marks a record that does not validate; it is skipped.
var ErrInvalid = errors.New("advisory: invalid OSV record")

func parseTime(s string) (*time.Time, error) {
	if s == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func clip(s string, n int) string {
	s = strings.ToValidUTF8(s, "")
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// NormalizeName is a package name as dependency nodes key it: PyPI in PEP
// 503 normal form, NuGet ids lower-cased (they ignore case), others as
// given.
func NormalizeName(eco, name string) string {
	switch eco {
	case EcoPyPI:
		return pypiSep.ReplaceAllString(strings.ToLower(name), "-")
	case EcoNuGet:
		return strings.ToLower(name)
	}
	return name
}

// Parse validates and normalizes one OSV record. A record with no
// affected package of our ecosystems is reported as such (not invalid).
func Parse(b []byte) (*Advisory, error) {
	if len(b) > maxRecordBytes {
		return nil, fmt.Errorf("%w: over %d bytes", ErrInvalid, maxRecordBytes)
	}
	var r osvRecord
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if !osvID.MatchString(r.ID) {
		return nil, fmt.Errorf("%w: id %q", ErrInvalid, r.ID)
	}
	mod, err := parseTime(r.Modified)
	if err != nil || mod == nil {
		return nil, fmt.Errorf("%w: %s: modified %q", ErrInvalid, r.ID, r.Modified)
	}
	a := &Advisory{ID: r.ID, Modified: *mod, Summary: clip(r.Summary, maxSummary), Details: clip(r.Details, maxDetails),
		DatabaseSeverity: clip(strings.ToUpper(strings.TrimSpace(r.DatabaseSpecific.Severity)), 32), Raw: b}
	if a.Published, err = parseTime(r.Published); err != nil {
		return nil, fmt.Errorf("%w: %s: published %q", ErrInvalid, r.ID, r.Published)
	}
	if a.Withdrawn, err = parseTime(r.Withdrawn); err != nil {
		return nil, fmt.Errorf("%w: %s: withdrawn %q", ErrInvalid, r.ID, r.Withdrawn)
	}
	for _, al := range r.Aliases {
		if osvID.MatchString(al) && len(a.Aliases) < 50 {
			a.Aliases = append(a.Aliases, al)
		}
	}
	for _, s := range r.Severity {
		if s.Type != "" && len(s.Score) <= 256 && len(a.Severity) < 8 {
			a.Severity = append(a.Severity, Severity{Type: clip(s.Type, 32), Score: clip(s.Score, 256)})
		}
	}
	for _, af := range r.Affected {
		eco, ok := osvEcosystems[af.Package.Ecosystem]
		name := strings.TrimSpace(af.Package.Name)
		if !ok || name == "" || len(name) > maxNameLen || !utf8.ValidString(name) {
			continue
		}
		if eco == EcoGo && (name == "stdlib" || name == "toolchain") {
			continue // the Go standard library has no dependency node
		}
		out := Affected{Ecosystem: eco, Package: NormalizeName(eco, name)}
		for _, rg := range af.Ranges {
			if rg.Type != "SEMVER" && rg.Type != "ECOSYSTEM" {
				continue
			}
			x := Range{Type: rg.Type}
			for _, e := range rg.Events {
				for _, k := range eventKinds {
					if v, ok := e[k]; ok && v != "" && len(v) <= 128 {
						x.Events = append(x.Events, Event{Kind: k, Version: v})
					}
				}
			}
			if len(x.Events) > 0 {
				out.Ranges = append(out.Ranges, x)
			}
		}
		for _, v := range af.Versions {
			if v != "" && len(v) <= 128 && len(out.Versions) < maxVersions {
				out.Versions = append(out.Versions, v)
			}
		}
		out.Symbols = symbols(eco, name, af.EcosystemSpecific)
		if len(out.Ranges) > 0 || len(out.Versions) > 0 {
			a.Affected = append(a.Affected, out)
		}
	}
	if len(a.Affected) == 0 {
		return a, errNotOurs
	}
	return a, nil
}

// symbols reads the vulnerable declarations a record names: Go's
// ecosystem_specific.imports[].symbols, RustSec's affects.functions.
func symbols(eco, module string, raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var out []string
	switch eco {
	case EcoGo:
		var es struct {
			Imports []struct {
				Path    string   `json:"path"`
				Symbols []string `json:"symbols"`
			} `json:"imports"`
		}
		if json.Unmarshal(raw, &es) != nil {
			return nil
		}
		for _, im := range es.Imports {
			dir := strings.TrimPrefix(strings.TrimPrefix(im.Path, module), "/")
			if im.Path != module && !strings.HasPrefix(im.Path, module+"/") {
				continue
			}
			if dir == "" {
				dir = "."
			}
			for _, s := range im.Symbols {
				out = append(out, dir+"::"+s)
			}
		}
	case EcoCargo:
		var es struct {
			Affects struct {
				Functions []string `json:"functions"`
			} `json:"affects"`
		}
		if json.Unmarshal(raw, &es) != nil {
			return nil
		}
		out = es.Affects.Functions
	}
	slices.Sort(out)
	out = slices.Compact(out)
	if len(out) > maxSymbols {
		out = out[:maxSymbols]
	}
	return out
}

// Affects reports whether version of ecosystem eco is in one of the
// ranges or listed. ok is false when a comparison it needed did not
// parse.
func Affects(eco, version string, ranges []Range, versions []string) (affected, ok bool) {
	if slices.Contains(versions, version) {
		return true, true
	}
	if _, good := Compare(eco, version, version); !good {
		return false, false
	}
	ok = true
	for _, rg := range ranges {
		evs := slices.Clone(rg.Events)
		bad := false
		slices.SortStableFunc(evs, func(a, b Event) int {
			switch {
			case a.Version == "0" && b.Version == "0":
				return 0
			case a.Version == "0":
				return -1
			case b.Version == "0":
				return 1
			}
			c, good := Compare(eco, a.Version, b.Version)
			bad = bad || !good
			return c
		})
		vuln := false
		for _, e := range evs {
			c := 1 // version vs the event's
			if e.Version != "0" {
				var good bool
				if c, good = Compare(eco, version, e.Version); !good {
					bad = true
					continue
				}
			}
			switch e.Kind {
			case "introduced":
				if c >= 0 {
					vuln = true
				}
			case "fixed", "limit":
				if c >= 0 {
					vuln = false
				}
			case "last_affected":
				if c > 0 {
					vuln = false
				}
			}
		}
		if bad {
			ok = false
		}
		if vuln {
			return true, ok
		}
	}
	return false, ok
}

// Fixed is the lowest fixed version among the ranges that affect version,
// or "".
func Fixed(eco, version string, ranges []Range) string {
	best := ""
	for _, rg := range ranges {
		if a, _ := Affects(eco, version, []Range{rg}, nil); !a {
			continue
		}
		for _, e := range rg.Events {
			if e.Kind != "fixed" {
				continue
			}
			if c, ok := Compare(eco, e.Version, version); !ok || c <= 0 {
				continue
			}
			if c, ok := Compare(eco, e.Version, best); best == "" || ok && c < 0 {
				best = e.Version
			}
		}
	}
	return best
}

// ReadZip calls fn for each record of an OSV bulk zip (one JSON file per
// record), under the untrusted-archive limits: no paths are used, only
// .json entries of at most 4 MB are read, at most 2,000,000 of them.
// It returns the records read and those skipped as invalid; records with
// no package of our ecosystems are neither.
func ReadZip(r io.ReaderAt, size int64, fn func(*Advisory) error) (read, skipped int, err error) {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return 0, 0, err
	}
	if len(zr.File) > maxZipEntries {
		return 0, 0, fmt.Errorf("advisory: the archive has over %d entries", maxZipEntries)
	}
	for _, f := range zr.File {
		if !f.Mode().IsRegular() || !strings.HasSuffix(f.Name, ".json") {
			continue
		}
		if f.UncompressedSize64 > maxRecordBytes {
			skipped++
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return read, skipped, err
		}
		b, err := io.ReadAll(io.LimitReader(rc, maxRecordBytes+1))
		_ = rc.Close()
		if err != nil {
			skipped++
			continue
		}
		a, err := Parse(b)
		switch {
		case errors.Is(err, errNotOurs):
			continue
		case err != nil:
			skipped++
			continue
		}
		read++
		if err := fn(a); err != nil {
			return read, skipped, err
		}
	}
	return read, skipped, nil
}
