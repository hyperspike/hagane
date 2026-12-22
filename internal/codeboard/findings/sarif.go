package findings

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// Run is one SARIF run: one tool's findings, with paths relative to the
// repository root.
type Run struct {
	Tool     string    `json:"tool"`
	Version  string    `json:"version,omitempty"`
	Findings []Finding `json:"findings"`
	// Skipped counts results left out: outside the repository, or
	// without a location or rule.
	Skipped int `json:"skipped,omitempty"`
}

// Finding is one result. Category is security, correctness or style
// (stored only in scopes that opt in); Level is error, warning or note.
type Finding struct {
	RuleID    string `json:"rule_id"`
	Level     string `json:"level"`
	Category  string `json:"category"`
	Path      string `json:"path"`
	StartLine int    `json:"start_line,omitempty"`
	EndLine   int    `json:"end_line,omitempty"`
	Message   string `json:"message,omitempty"`
	// Fingerprint is the tool's own (SARIF partialFingerprints or
	// fingerprints), when it gives one; the server derives one otherwise.
	Fingerprint string `json:"fingerprint,omitempty"`
	Suppressed  bool   `json:"suppressed,omitempty"`
}

// Categories and levels.
const (
	Security    = "security"
	Correctness = "correctness"
	Style       = "style"
	LevelError  = "error"
	LevelWarn   = "warning"
	LevelNote   = "note"
)

type sarifLog struct {
	Runs []struct {
		Tool struct {
			Driver struct {
				Name            string      `json:"name"`
				Version         string      `json:"version"`
				SemanticVersion string      `json:"semanticVersion"`
				Rules           []sarifRule `json:"rules"`
			} `json:"driver"`
		} `json:"tool"`
		OriginalURIBaseIDs map[string]struct {
			URI string `json:"uri"`
		} `json:"originalUriBaseIds"`
		Results []struct {
			RuleID    string `json:"ruleId"`
			RuleIndex *int   `json:"ruleIndex"`
			Rule      *struct {
				ID    string `json:"id"`
				Index *int   `json:"index"`
			} `json:"rule"`
			Level   string `json:"level"`
			Message struct {
				Text string `json:"text"`
			} `json:"message"`
			Locations []struct {
				PhysicalLocation struct {
					ArtifactLocation struct {
						URI       string `json:"uri"`
						URIBaseID string `json:"uriBaseId"`
					} `json:"artifactLocation"`
					Region struct {
						StartLine int `json:"startLine"`
						EndLine   int `json:"endLine"`
					} `json:"region"`
				} `json:"physicalLocation"`
			} `json:"locations"`
			PartialFingerprints map[string]string `json:"partialFingerprints"`
			Fingerprints        map[string]string `json:"fingerprints"`
			Suppressions        []struct {
				Status string `json:"status"`
			} `json:"suppressions"`
			Properties sarifProps `json:"properties"`
		} `json:"results"`
	} `json:"runs"`
}

type sarifRule struct {
	ID                   string `json:"id"`
	DefaultConfiguration struct {
		Level string `json:"level"`
	} `json:"defaultConfiguration"`
	ShortDescription struct {
		Text string `json:"text"`
	} `json:"shortDescription"`
	Properties sarifProps `json:"properties"`
}

type sarifProps struct {
	Tags             []string `json:"tags"`
	SecuritySeverity any      `json:"security-severity"`
	// Category is EncodeSARIF's: the category the client's own analysers
	// gave the finding, which the tags and level can't always say.
	Category string `json:"codeboard-category"`
}

func (p sarifProps) security() bool {
	if p.SecuritySeverity != nil {
		return true
	}
	return slices.ContainsFunc(p.Tags, func(t string) bool {
		t = strings.ToLower(t)
		return t == "security" || strings.HasPrefix(t, "external/cwe/") || strings.HasPrefix(t, "cwe-")
	})
}

// ParseSARIF reads a SARIF 2.1.0 log. root is the repository's absolute
// path: file URIs inside it become relative paths, and results outside
// it are skipped.
func ParseSARIF(r io.Reader, root string) ([]Run, error) {
	var log sarifLog
	dec := json.NewDecoder(r)
	if err := dec.Decode(&log); err != nil {
		return nil, fmt.Errorf("read SARIF: %w", err)
	}
	root = filepath.Clean(root)
	var out []Run
	for _, run := range log.Runs {
		d := run.Tool.Driver
		rn := Run{Tool: strings.TrimSpace(d.Name), Version: cmp.Or(d.SemanticVersion, d.Version)}
		if rn.Tool == "" {
			rn.Tool = "unknown"
		}
		rules := map[string]sarifRule{}
		for _, rl := range d.Rules {
			rules[rl.ID] = rl
		}
		bases := map[string]string{}
		for id, b := range run.OriginalURIBaseIDs {
			bases[id] = b.URI
		}
		for _, res := range run.Results {
			id, idx := res.RuleID, res.RuleIndex
			if res.Rule != nil {
				if id == "" {
					id = res.Rule.ID
				}
				if idx == nil {
					idx = res.Rule.Index
				}
			}
			var rule sarifRule
			if rl, ok := rules[id]; ok && id != "" {
				rule = rl
			} else if idx != nil && *idx >= 0 && *idx < len(d.Rules) {
				rule = d.Rules[*idx]
				if id == "" {
					id = rule.ID
				}
			}
			if id == "" || len(res.Locations) == 0 {
				rn.Skipped++
				continue
			}
			loc := res.Locations[0].PhysicalLocation
			p, ok := repoPath(loc.ArtifactLocation.URI, bases[loc.ArtifactLocation.URIBaseID], root)
			if !ok {
				rn.Skipped++
				continue
			}
			f := Finding{RuleID: id, Path: p, StartLine: max(loc.Region.StartLine, 0), Message: strings.TrimSpace(res.Message.Text)}
			f.EndLine = max(loc.Region.EndLine, f.StartLine)
			if f.Message == "" {
				f.Message = rule.ShortDescription.Text
			}
			f.Level = level(cmp.Or(res.Level, rule.DefaultConfiguration.Level))
			switch c := res.Properties.Category; {
			case c == Security || c == Correctness || c == Style:
				f.Category = c
			case rule.Properties.security() || res.Properties.security():
				f.Category = Security
			case f.Level == LevelNote:
				f.Category = Style
			default:
				f.Category = Correctness
			}
			f.Fingerprint = fingerprintOf(res.PartialFingerprints, res.Fingerprints)
			for _, s := range res.Suppressions {
				if s.Status != "rejected" {
					f.Suppressed = true
				}
			}
			rn.Findings = append(rn.Findings, f)
		}
		out = append(out, rn)
	}
	return out, nil
}

func level(l string) string {
	switch l {
	case LevelError:
		return LevelError
	case "note", "none":
		return LevelNote
	}
	return LevelWarn
}

// fingerprintOf is the tool's own fingerprint, as stable text: every
// key=value pair, in key order.
func fingerprintOf(sets ...map[string]string) string {
	for _, m := range sets {
		if len(m) == 0 {
			continue
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = k + "=" + m[k]
		}
		return strings.Join(parts, ";")
	}
	return ""
}

// repoPath turns a SARIF artifact URI into a path relative to the
// repository root, or reports that it is outside it.
func repoPath(uri, base, root string) (string, bool) {
	if uri == "" {
		return "", false
	}
	if base != "" && !strings.Contains(uri, "://") && !strings.HasPrefix(uri, "/") {
		uri = strings.TrimSuffix(base, "/") + "/" + uri
	}
	if u, err := url.Parse(uri); err == nil && u.Scheme == "file" {
		abs := filepath.Clean(filepath.FromSlash(u.Path))
		rel, err := filepath.Rel(root, abs)
		if err != nil {
			return "", false
		}
		uri = filepath.ToSlash(rel)
	} else if err == nil && u.Scheme != "" {
		return "", false
	} else if dec, err := url.PathUnescape(uri); err == nil {
		uri = dec
	}
	p := path.Clean(strings.TrimPrefix(uri, "./"))
	if p == "." || p == ".." || strings.HasPrefix(p, "../") || strings.HasPrefix(p, "/") {
		return "", false
	}
	return p, true
}
