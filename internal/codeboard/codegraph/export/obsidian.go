package export

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

const (
	// obsidianMaxLinks caps the "Depends on" and "Used by" lists of a note.
	obsidianMaxLinks = 200
	// maxSegment is the most bytes of one sanitised path segment.
	maxSegment = 120
	// maxDepth is the most directories a note path keeps; deeper ones are
	// folded into the file name.
	maxDepth = 24
	// maxText bounds a symbol name or signature written into a note.
	maxText = 1000
)

// obsidianSink collects the graph and writes, at End, a zip of Markdown
// notes: one per source file under a folder named after the repository,
// plus README.md and index.md. Every path segment is sanitised, so entries
// are always relative, without . or .. segments, dotfiles, backslashes,
// control or Windows-reserved characters, and unique ignoring case.
type obsidianSink struct {
	w      io.Writer
	g      codegraph.Graph
	files  map[string]*obsFile
	fileOf map[string]string              // node key -> file path
	deps   map[string]map[string]struct{} // file -> files it depends on
	nodes  int
	nofile int
	edges  bool
}

type obsFile struct {
	path        string
	language    string
	summary     string
	community   *int
	communities map[int]int
	symbols     []obsSymbol
}

type obsSymbol struct {
	name, kind, sig string
	start, end      int
	test            bool
}

func newObsidian(w io.Writer) *obsidianSink {
	return &obsidianSink{w: w, files: map[string]*obsFile{}, fileOf: map[string]string{},
		deps: map[string]map[string]struct{}{}}
}

func (s *obsidianSink) Begin(g codegraph.Graph) error {
	s.g = g
	return nil
}

func (s *obsidianSink) Node(n codegraph.NodeView) error {
	if s.edges {
		return errOrder
	}
	s.nodes++
	if n.File == "" {
		s.nofile++
		return nil
	}
	f := s.files[n.File]
	if f == nil {
		f = &obsFile{path: n.File, communities: map[int]int{}}
		s.files[n.File] = f
	}
	s.fileOf[n.Key] = f.path
	if n.Kind == "file" {
		if n.Language != "" {
			f.language = n.Language
		}
		f.summary = n.Summary
		if n.Community != nil {
			c := *n.Community
			f.community = &c
		}
		return nil
	}
	if f.language == "" {
		f.language = n.Language
	}
	if n.Community != nil {
		f.communities[*n.Community]++
	}
	f.symbols = append(f.symbols, obsSymbol{name: clip(n.Name), kind: clip(n.Kind), sig: clip(n.Signature),
		start: n.StartLine, end: n.EndLine, test: n.Test != nil})
	return nil
}

func (s *obsidianSink) Edge(e codegraph.EdgeView) error {
	s.edges = true
	a, ok1 := s.fileOf[e.Src]
	b, ok2 := s.fileOf[e.Dst]
	if !ok1 || !ok2 || a == b {
		return nil
	}
	d := s.deps[a]
	if d == nil {
		d = map[string]struct{}{}
		s.deps[a] = d
	}
	d[b] = struct{}{}
	return nil
}

func (s *obsidianSink) End(truncated bool) error {
	top := sanitizeSegment(s.g.Repo)
	if s.g.Repo == "" {
		top = "graph"
	}
	paths := sortedKeys(s.files)
	notes := notePaths(paths)

	usedBy := map[string]map[string]struct{}{}
	for a, ds := range s.deps {
		for b := range ds {
			u := usedBy[b]
			if u == nil {
				u = map[string]struct{}{}
				usedBy[b] = u
			}
			u[a] = struct{}{}
		}
	}

	bw := newOut(s.w)
	zw := zip.NewWriter(bw.w)
	put := func(name, body string) error {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: top + "/" + name, Method: zip.Deflate})
		if err != nil {
			return err
		}
		_, err = io.WriteString(w, body)
		return err
	}
	if err := put("README.md", s.readme(truncated, len(paths))); err != nil {
		return err
	}
	if err := put("index.md", s.index(paths, notes)); err != nil {
		return err
	}
	for _, p := range paths {
		if err := put(notes[p], s.note(s.files[p], notes, s.deps[p], usedBy[p])); err != nil {
			return err
		}
	}
	if err := zw.Close(); err != nil {
		return err
	}
	return bw.flush()
}

func (s *obsidianSink) readme(truncated bool, files int) string {
	var b strings.Builder
	b.WriteString("# " + mdText(s.g.Repo) + "\n\n")
	b.WriteString("Exported from Codeboard: the code graph of repository " + mdCode(s.g.Repo))
	if s.g.Ref != "" {
		b.WriteString(", ref " + mdCode(s.g.Ref))
	}
	if s.g.HeadCommit != "" {
		b.WriteString(", commit " + mdCode(s.g.HeadCommit))
	}
	b.WriteString(".\n\n")
	fmt.Fprintf(&b, "%d nodes in %d file notes", s.nodes, files)
	if s.nofile > 0 {
		fmt.Fprintf(&b, " (nodes without a file, not included: %d)", s.nofile)
	}
	b.WriteString(". Open this folder as an Obsidian vault and start from [[index.md|the index]].\n\n")
	if truncated {
		b.WriteString("**Truncated:** the export stopped at the node limit, so some files and links are missing.\n")
	} else {
		b.WriteString("Complete: the export was not truncated.\n")
	}
	return b.String()
}

func (s *obsidianSink) index(paths []string, notes map[string]string) string {
	byComm := map[int][]string{}
	var none []string
	for _, p := range paths {
		if c, ok := s.files[p].primary(); ok {
			byComm[c] = append(byComm[c], p)
		} else {
			none = append(none, p)
		}
	}
	comms := make([]int, 0, len(byComm))
	for c := range byComm {
		comms = append(comms, c)
	}
	sort.Ints(comms)
	var b strings.Builder
	b.WriteString("# Index\n\n")
	for _, c := range comms {
		fmt.Fprintf(&b, "## Community %d\n\n", c)
		for _, p := range byComm[c] {
			b.WriteString("- " + wikilink(notes[p]) + "\n")
		}
		b.WriteString("\n")
	}
	if len(none) > 0 {
		b.WriteString("## No community\n\n")
		for _, p := range none {
			b.WriteString("- " + wikilink(notes[p]) + "\n")
		}
		b.WriteString("\n")
	}
	return b.String()
}

func (s *obsidianSink) note(f *obsFile, notes map[string]string, deps, used map[string]struct{}) string {
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString("kind: file\n")
	if f.language != "" {
		b.WriteString("language: " + yamlString(f.language) + "\n")
	}
	b.WriteString("path: " + yamlString(f.path) + "\n")
	if c, ok := f.primary(); ok {
		b.WriteString("community: " + strconv.Itoa(c) + "\n")
		b.WriteString("tags: [community/" + strconv.Itoa(c) + "]\n")
	}
	b.WriteString("---\n\n")
	b.WriteString("# " + mdText(f.path) + "\n\n")
	if f.summary != "" {
		b.WriteString(mdText(f.summary) + "\n\n")
	}
	if len(f.symbols) > 0 {
		b.WriteString("## Symbols\n\n")
		for _, sym := range f.symbols {
			b.WriteString("- " + mdCode(sym.name) + " (" + mdText(sym.kind))
			if sym.start > 0 {
				if sym.end > sym.start {
					fmt.Fprintf(&b, ", lines %d-%d", sym.start, sym.end)
				} else {
					fmt.Fprintf(&b, ", line %d", sym.start)
				}
			}
			if sym.test {
				b.WriteString(", test")
			}
			b.WriteString(")")
			if sym.sig != "" {
				b.WriteString(": " + mdCode(sym.sig))
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	links := func(title string, set map[string]struct{}) {
		if len(set) == 0 {
			return
		}
		b.WriteString("## " + title + "\n\n")
		ls := make([]string, 0, len(set))
		for p := range set {
			ls = append(ls, notes[p])
		}
		sort.Strings(ls)
		for i, l := range ls {
			if i == obsidianMaxLinks {
				fmt.Fprintf(&b, "- and %d more\n", len(ls)-i)
				break
			}
			b.WriteString("- " + wikilink(l) + "\n")
		}
		b.WriteString("\n")
	}
	links("Depends on", deps)
	links("Used by", used)
	return b.String()
}

// primary is the file's community: its file node's, else the commonest
// among its symbols (the lowest on a tie).
func (f *obsFile) primary() (int, bool) {
	if f.community != nil {
		return *f.community, true
	}
	best, n := 0, 0
	for c, k := range f.communities {
		if k > n || (k == n && c < best) {
			best, n = c, k
		}
	}
	return best, n > 0
}

// notePaths maps each repository file path to a unique, safe note path
// relative to the vault's top folder. Paths are assigned in sorted order;
// collisions (ignoring case, and with directories) get a -2, -3... suffix.
func notePaths(paths []string) map[string]string {
	type parts struct{ dir, base string }
	split := make(map[string]parts, len(paths))
	taken := map[string]bool{"readme.md": true, "index.md": true}
	for _, p := range paths {
		dir, base := notePath(p)
		split[p] = parts{dir, base}
		// Reserve every directory so no note takes a directory's name.
		for d := dir; d != ""; {
			taken[strings.ToLower(d)] = true
			i := strings.LastIndexByte(d, '/')
			if i < 0 {
				break
			}
			d = d[:i]
		}
	}
	notes := make(map[string]string, len(paths))
	for _, p := range paths {
		sp := split[p]
		prefix := ""
		if sp.dir != "" {
			prefix = sp.dir + "/"
		}
		name := prefix + sp.base + ".md"
		for n := 2; taken[strings.ToLower(name)]; n++ {
			name = prefix + sp.base + "-" + strconv.Itoa(n) + ".md"
		}
		taken[strings.ToLower(name)] = true
		notes[p] = name
	}
	return notes
}

// notePath splits a repository path into sanitised directories and a
// sanitised file name (without the .md extension).
func notePath(p string) (dir, base string) {
	var segs []string
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == "." {
			continue
		}
		segs = append(segs, seg)
	}
	if len(segs) == 0 {
		return "", "_"
	}
	if len(segs) > maxDepth {
		segs = append(segs[:maxDepth-1:maxDepth-1], strings.Join(segs[maxDepth-1:], "_"))
	}
	for i, seg := range segs {
		segs[i] = sanitizeSegment(seg)
	}
	n := len(segs) - 1
	return strings.Join(segs[:n], "/"), segs[n]
}

// windowsReserved are device names Windows will not create as files, with
// or without an extension.
var windowsReserved = map[string]bool{"con": true, "prn": true, "aux": true, "nul": true,
	"com0": true, "com1": true, "com2": true, "com3": true, "com4": true, "com5": true, "com6": true,
	"com7": true, "com8": true, "com9": true, "lpt0": true, "lpt1": true, "lpt2": true, "lpt3": true,
	"lpt4": true, "lpt5": true, "lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true}

// sanitizeSegment makes one path segment safe on every file system and in
// an Obsidian wikilink: unsafe characters become _, leading dots and
// trailing dots or spaces become _, Windows device names get a _ prefix,
// and the result is at most maxSegment bytes and never empty.
func sanitizeSegment(s string) string {
	var b strings.Builder
	for _, r := range strings.ToValidUTF8(s, "_") {
		if b.Len()+utf8.RuneLen(r) > maxSegment {
			break
		}
		switch {
		case r < 0x20, r == 0x7F, r >= 0x80 && r < 0xA0, r == 0xFFFD,
			unicode.Is(unicode.Cf, r), r == 0x2028, r == 0x2029,
			strings.ContainsRune(`<>:"|?*\/#^[]%`, r):
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	out := []byte(b.String())
	for i := 0; i < len(out) && (out[i] == '.' || out[i] == ' '); i++ {
		out[i] = '_'
	}
	for i := len(out) - 1; i >= 0 && (out[i] == '.' || out[i] == ' '); i-- {
		out[i] = '_'
	}
	seg := string(out)
	if seg == "" {
		return "_"
	}
	stem := seg
	if i := strings.IndexByte(stem, '.'); i >= 0 {
		stem = stem[:i]
	}
	if windowsReserved[strings.ToLower(strings.TrimRight(stem, " "))] {
		seg = "_" + seg
	}
	return seg
}

// wikilink links a note by its sanitised path, which cannot contain ]], |,
// #, ^ or a newline, shown by its file name.
func wikilink(note string) string {
	name := strings.TrimSuffix(note[strings.LastIndexByte(note, '/')+1:], ".md")
	return "[[" + note + "|" + name + "]]"
}

// clip bounds untrusted text written into a note, on a rune boundary.
func clip(s string) string {
	s = strings.ToValidUTF8(s, "�")
	if len(s) <= maxText {
		return s
	}
	i := maxText
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i] + "…"
}

// oneLine replaces line breaks and other control characters with spaces.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7F || (r >= 0x80 && r < 0xA0) || r == 0x2028 || r == 0x2029 {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "�"))
}

// mdText is s as inline Markdown text on one line, with Markdown and
// Obsidian syntax (links, tags, embeds, HTML, math, comments) escaped.
func mdText(s string) string {
	var b strings.Builder
	for _, r := range oneLine(clip(s)) {
		if strings.ContainsRune("\\`*_{}[]<>()#+!|~&$%=^", r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// mdCode is s as a Markdown code span on one line, its delimiter longer
// than any run of backticks inside.
func mdCode(s string) string {
	s = oneLine(clip(s))
	longest, run := 0, 0
	for _, r := range s {
		if r == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	fence := strings.Repeat("`", longest+1)
	if longest > 0 || strings.HasPrefix(s, " ") || strings.HasSuffix(s, " ") {
		return fence + " " + s + " " + fence
	}
	return fence + s + fence
}

// yamlString is s as a double-quoted YAML scalar (JSON strings are valid
// YAML).
func yamlString(s string) string {
	b, _ := json.Marshal(oneLine(clip(s)))
	return string(b)
}
