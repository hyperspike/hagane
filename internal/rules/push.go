package rules

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

// Push rules read what reaches a ref: the files its commits change and
// their metadata. Like the other commit rules they apply to every commit a
// write brings onto a matching ref, pushed or already in the repo, and to
// what Hagane writes there (the web editor's commits, merges).
const (
	// MaxFileSize: no file over max_file_size MiB.
	MaxFileSize = "max_file_size"
	// FilePathRestriction: no change to a path matching
	// restricted_file_paths, deletion included.
	FilePathRestriction = "file_path_restriction"
	// FileExtensionRestriction: no change to a file whose name ends in one
	// of restricted_file_extensions.
	FileExtensionRestriction = "file_extension_restriction"
	// MaxFilePathLength: no path longer than max_file_path_length bytes.
	MaxFilePathLength = "max_file_path_length"
	// CommitMessagePattern: every commit's message passes the pattern.
	CommitMessagePattern = "commit_message_pattern"
	// CommitAuthorEmailPattern: every commit's author email passes it.
	CommitAuthorEmailPattern = "commit_author_email_pattern"
	// CommitterEmailPattern: every commit's committer email passes it.
	CommitterEmailPattern = "committer_email_pattern"
)

// FileRules are the push rules that read the files a commit changes.
var FileRules = []string{MaxFileSize, FilePathRestriction, FileExtensionRestriction, MaxFilePathLength}

// PatternRules are the push rules that read a commit's metadata.
var PatternRules = []string{CommitMessagePattern, CommitAuthorEmailPattern, CommitterEmailPattern}

// PushRules are all of them.
var PushRules = append(append([]string{}, FileRules...), PatternRules...)

// IsPushRule says rule is one.
func IsPushRule(rule string) bool {
	for _, r := range PushRules {
		if r == rule {
			return true
		}
	}
	return false
}

// Limits on push rules' parameters.
const (
	MaxFileSizeMiB   = 1024
	MaxPathLength    = 4096
	MaxPatternLength = 1000
	MaxRestricted    = 50
)

// FileParams are the file rules' parameters; each rule reads its own.
type FileParams struct {
	MaxFileSize   int      `json:"max_file_size,omitempty"` // MiB
	Paths         []string `json:"restricted_file_paths,omitempty"`
	Extensions    []string `json:"restricted_file_extensions,omitempty"`
	MaxPathLength int      `json:"max_file_path_length,omitempty"`
}

// Only is the parameters of one file rule.
func (p FileParams) Only(rule string) FileParams {
	switch rule {
	case MaxFileSize:
		return FileParams{MaxFileSize: p.MaxFileSize}
	case FilePathRestriction:
		return FileParams{Paths: p.Paths}
	case FileExtensionRestriction:
		return FileParams{Extensions: p.Extensions}
	case MaxFilePathLength:
		return FileParams{MaxPathLength: p.MaxPathLength}
	}
	return FileParams{}
}

// With sets one file rule's parameters from o.
func (p FileParams) With(rule string, o FileParams) FileParams {
	switch rule {
	case MaxFileSize:
		p.MaxFileSize = o.MaxFileSize
	case FilePathRestriction:
		p.Paths = o.Paths
	case FileExtensionRestriction:
		p.Extensions = o.Extensions
	case MaxFilePathLength:
		p.MaxPathLength = o.MaxPathLength
	}
	return p
}

// Extension is an extension as a rule keeps it: lower case, with its dot.
// It refuses what isn't one.
func Extension(s string) (string, bool) {
	e := strings.ToLower(strings.TrimSpace(s))
	e = strings.TrimPrefix(e, "*")
	if !strings.HasPrefix(e, ".") {
		e = "." + e
	}
	if len(e) < 2 || len(e) > 64 || strings.ContainsAny(e, "/\\*?") {
		return "", false
	}
	return e, true
}

// PathRestricted says p matches one of the restricted paths, or nothing.
func (p FileParams) PathRestricted(file string) string {
	for _, g := range p.Paths {
		if Match(g, file) {
			return g
		}
	}
	return ""
}

// ExtensionRestricted says which restricted extension file has, or "".
func (p FileParams) ExtensionRestricted(file string) string {
	base := strings.ToLower(path.Base(file))
	for _, e := range p.Extensions {
		if strings.HasSuffix(base, e) && len(base) > len(e) {
			return e
		}
	}
	return ""
}

// Pattern operators.
const (
	StartsWith = "starts_with"
	EndsWith   = "ends_with"
	Contains   = "contains"
	Regex      = "regex"
)

// PatternParams are a pattern rule's: what passes is what matches, or
// with Negate what doesn't. Name is how the pusher is told it.
type PatternParams struct {
	Name     string `json:"name,omitempty"`
	Operator string `json:"operator"`
	Pattern  string `json:"pattern"`
	Negate   bool   `json:"negate,omitempty"`
}

// Check says what's wrong with the parameters, or "".
func (p PatternParams) Check() string {
	switch p.Operator {
	case StartsWith, EndsWith, Contains:
	case Regex:
		if _, err := regexp.Compile(p.Pattern); err != nil {
			return "not a regular expression: " + err.Error()
		}
	default:
		return "operator is starts_with, ends_with, contains or regex"
	}
	if p.Pattern == "" || len(p.Pattern) > MaxPatternLength {
		return fmt.Sprintf("a pattern has 1 to %d characters", MaxPatternLength)
	}
	if len(p.Name) > 100 {
		return "a name has at most 100 characters"
	}
	return ""
}

// Matcher compiles the parameters into a test of whether s passes.
func (p PatternParams) Matcher() func(s string) bool {
	var m func(string) bool
	switch p.Operator {
	case StartsWith:
		m = func(s string) bool { return strings.HasPrefix(s, p.Pattern) }
	case EndsWith:
		m = func(s string) bool { return strings.HasSuffix(s, p.Pattern) }
	case Contains:
		m = func(s string) bool { return strings.Contains(s, p.Pattern) }
	default:
		re, err := regexp.Compile(p.Pattern)
		if err != nil {
			return func(string) bool { return false } // fails closed
		}
		m = re.MatchString
	}
	return func(s string) bool { return m(s) != p.Negate }
}

// Describe is the pattern as the pusher is told it: "must start with
// "JIRA-"".
func (p PatternParams) Describe() string {
	verb := map[string]string{StartsWith: "start with", EndsWith: "end with", Contains: "contain", Regex: "match"}[p.Operator]
	if p.Negate {
		return "must not " + verb + " " + fmt.Sprintf("%q", p.Pattern)
	}
	return "must " + verb + " " + fmt.Sprintf("%q", p.Pattern)
}
