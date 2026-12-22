package extract

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// Documents linked to code by history (docs/decisions/doc-history-links.md).
// A doc_link node in the synthetic file HistoryPath stands for a document
// that describes a file: written in the change that added the file
// (created), or kept up to date with it (edited). It has a Documents edge
// to the file and a DocumentedIn edge to the document. Neither is a
// dependency kind.
const (
	DocLinkKind     = codegraph.DocLinkKind
	Documents       = codegraph.DocumentsKind
	DocumentedIn    = codegraph.DocumentedInKind
	docLinkPrefix   = "doclink:"
	docLinkBulk     = 50 // a unit touching more files is bundled, and not counted for edits
	docLinkFocused  = 12 // most target files a focused unit adds
	docLinkMinEdits = 2  // fewest shared units for an edit link
	docLinkJaccard  = 30 // percent
	docLinkMaxConf  = 90
	docLinkMaxText  = 4 << 20
)

// docLanguages are the file languages that count as documents. HTML
// pages are left out (an app's index.html is code), and so is SVG that is
// not a draw.io diagram (icons).
var docLanguages = map[string]bool{"markdown": true, "mdoc": true, "drawio": true}

// conventionDocs change in most commits, by convention, and describe
// nothing in particular.
var conventionDocs = map[string]bool{"changelog.md": true, "news.md": true, "changes.md": true, "history.md": true,
	"release_notes.md": true, "release-notes.md": true}

// fixtureDirs hold test inputs: a document there describes nothing.
var fixtureDirs = map[string]bool{"testdata": true, "fixtures": true, "__fixtures__": true, "__snapshots__": true}

// nonTargetExts are files no document describes as code: images (a PNG
// beside a diagram is its render), data, archives, fonts and media.
var nonTargetExts = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".bmp": true,
	".ico": true, ".svg": true, ".avif": true, ".tif": true, ".tiff": true, ".jsonl": true, ".log": true, ".csv": true,
	".tsv": true, ".zip": true, ".gz": true, ".tgz": true, ".tar": true, ".xz": true, ".zst": true, ".woff": true,
	".woff2": true, ".ttf": true, ".otf": true, ".eot": true, ".pdf": true, ".mp3": true, ".mp4": true, ".webm": true,
	".wasm": true, ".so": true, ".a": true, ".bin": true}

// metaFiles describe the repository, not its code.
var metaFiles = map[string]bool{"LICENSE": true, "LICENCE": true, "COPYING": true, "NOTICE": true, "AUTHORS": true,
	"CODEOWNERS": true, "OWNERS": true, "MAINTAINERS": true}

// docLinkStopWords are words too common in file names to tie a file to a
// document by themselves: a stem made only of them (install_test,
// user_service) scores nothing by its words.
var docLinkStopWords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`test tests spec config configs user users main index util utils helper helpers
		common types type api service server client model models handler handlers data base core lib app src
		internal default options setup init install store view views page mod new list get set run go js ts`) {
		docLinkStopWords[w] = true
	}
}

// DocLinks adds doc_link nodes to the synthetic history file (creating it
// if CoChange made none) from units: the changes on the synced commit's
// first-parent line, newest first, each diffed against its first parent.
// Only the documents' own text is read, to choose among documents in a
// bundled change. With no links, files are returned unchanged with the
// reason.
func DocLinks(opts Options, files []codegraph.File, units []Commit) ([]codegraph.File, string) {
	if len(units) > CoChangeWindow {
		units = units[:CoChangeWindow]
	}
	fsys := FSOf(opts)
	docs := map[string]bool{}
	known := map[string]bool{} // files with a node: targets or not, decided
	targets := map[string]bool{}
	for _, f := range files {
		if strings.HasPrefix(f.Path, ".codeboard/") {
			continue
		}
		i := slices.IndexFunc(f.Nodes, func(n codegraph.Node) bool { return n.Key == f.Path && n.Kind == "file" })
		if i < 0 {
			continue
		}
		known[f.Path] = true
		switch {
		case docLanguages[f.Language]:
			if docSource(f.Path) {
				docs[f.Path] = true
			}
		case docTarget(f.Path, f.Nodes[i].Attrs):
			targets[f.Path] = true
		}
	}
	if len(docs) == 0 {
		return files, "no documents"
	}
	// A file no extractor read is a target if it is a corpus file (a
	// template, a unit file, a plist, an APKBUILD), as a change pair's
	// bare file is; it then gets a bare file node.
	bare := map[string]bool{}
	isTarget := func(p string) bool {
		if known[p] {
			return targets[p]
		}
		if ok, done := bare[p]; done {
			return ok
		}
		bare[p] = docTarget(p, nil) && corpusFile(opts, fsys, p)
		return bare[p]
	}
	type link struct {
		rule string
		conf int
	}
	links := map[[2]string]link{}
	add := func(doc, file, rule string, conf int) {
		if _, ok := links[[2]string{doc, file}]; !ok {
			links[[2]string{doc, file}] = link{rule, conf}
		}
	}
	texts := map[string]docText{}
	text := func(doc string) docText {
		t, ok := texts[doc]
		if !ok {
			if b, err := fs.ReadFile(fsys, doc); err == nil && len(b) <= docLinkMaxText {
				t = newDocText(string(b))
			}
			texts[doc] = t
		}
		return t
	}

	// Created with the document, oldest unit first so a document deleted
	// and added again keeps its first links.
	created := map[string]int{} // document -> index of the unit that added it
	for i := len(units) - 1; i >= 0; i-- {
		u := units[i]
		var newDocs, added []string
		for _, p := range u.Added {
			if docs[p] {
				newDocs = append(newDocs, p)
				if _, ok := created[p]; !ok {
					created[p] = i
				}
			}
			if isTarget(p) {
				added = append(added, p)
			}
		}
		if len(newDocs) == 0 || len(added) == 0 {
			continue
		}
		slices.Sort(added)
		if len(u.Paths) <= docLinkBulk && len(added) <= docLinkFocused {
			for _, d := range newDocs {
				for _, f := range added {
					add(d, f, "created", 80)
				}
			}
			continue
		}
		var cands []string
		for _, p := range u.Paths {
			if docs[p] && strings.Contains(p, "/") {
				cands = append(cands, p)
			}
		}
		slices.Sort(cands)
		cands = slices.Compact(cands)
		for _, f := range added {
			best, score, tie := "", 0.0, false
			for _, d := range cands {
				switch s := text(d).score(f); {
				case s > score:
					best, score, tie = d, s, false
				case s == score && s > 0:
					tie = true
				}
			}
			if best != "" && score >= 1 && !tie {
				add(best, f, "created", 60)
			}
		}
	}

	// Edited with the document, over units of at most docLinkBulk files.
	count := map[string]int{}
	var counted []int
	paths := make([][]string, len(units)) // each counted unit's paths, sorted and unique
	for i, u := range units {
		if len(u.Paths) > docLinkBulk {
			continue
		}
		counted = append(counted, i)
		paths[i] = slices.Compact(slices.Sorted(slices.Values(u.Paths)))
		for _, p := range paths[i] {
			count[p]++
		}
	}
	for _, d := range slices.Sorted(maps.Keys(docs)) {
		if !strings.Contains(d, "/") {
			continue
		}
		dir := path.Dir(d) + "/"
		co := map[string]int{}
		for _, i := range counted {
			if _, in := slices.BinarySearch(paths[i], d); !in {
				continue
			}
			if c, ok := created[d]; ok && c == i {
				continue
			}
			for _, p := range paths[i] {
				if p != d && strings.HasPrefix(p, dir) && isTarget(p) {
					co[p]++
				}
			}
		}
		for f, c := range co {
			union := count[d] + count[f] - c
			if c < docLinkMinEdits || union <= 0 || c*100 < docLinkJaccard*union {
				continue
			}
			add(d, f, "edited", min(c*100/union/10*10, docLinkMaxConf))
		}
	}
	if len(links) == 0 {
		return files, "no documents arrive with or change with code"
	}

	// The caller's files are left as they were: the history file is
	// copied before links are added to it.
	files = slices.Clone(files)
	present := map[string]bool{}
	for _, f := range files {
		present[f.Path] = true
	}
	hi := slices.IndexFunc(files, func(f codegraph.File) bool { return f.Path == HistoryPath })
	if hi < 0 {
		files = append(files, codegraph.File{Path: HistoryPath})
		hi = len(files) - 1
	} else {
		files[hi].Nodes, files[hi].Edges = slices.Clone(files[hi].Nodes), slices.Clone(files[hi].Edges)
	}
	keys := make([][2]string, 0, len(links))
	for k := range links {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b [2]string) int { return strings.Compare(a[0]+"\x00"+a[1], b[0]+"\x00"+b[1]) })
	for _, k := range keys {
		if f := k[1]; !present[f] {
			present[f] = true
			files = append(files, codegraph.File{Path: f, Nodes: []codegraph.Node{{Key: f, Kind: "file", Name: path.Base(f)}}})
		}
	}
	out := &files[hi]
	for _, k := range keys {
		l := links[k]
		key := DocLinkKey(k[0], k[1])
		out.Nodes = append(out.Nodes, codegraph.Node{Key: key, Kind: DocLinkKind, Name: truncateName(k[0] + " → " + k[1]),
			Attrs: map[string]any{"document": k[0], "file": k[1], "rule": l.rule, "confidence": l.conf}})
		out.Edges = append(out.Edges,
			codegraph.Edge{Src: key, Dst: k[1], Kind: Documents, Provenance: "inferred", Confidence: l.conf},
			codegraph.Edge{Src: key, Dst: k[0], Kind: DocumentedIn, Provenance: "inferred", Confidence: l.conf})
	}
	sortFile(out)
	slices.SortFunc(files, func(a, b codegraph.File) int { return strings.Compare(a.Path, b.Path) })
	return files, ""
}

// DocLinkKey is the doc_link node key of document doc describing file.
func DocLinkKey(doc, file string) string {
	key := docLinkPrefix + doc + "|" + file
	if len(key) > 1024 {
		sum := sha256.Sum256([]byte(key))
		key = docLinkPrefix + hex.EncodeToString(sum[:])
	}
	return key
}

func truncateName(s string) string {
	if len(s) <= 1000 {
		return s
	}
	cut := 1000
	for cut > 0 && !isRuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// docSource reports whether a document at p may link to code: not a
// fixture, repository meta, or a file changed in most commits by
// convention.
func docSource(p string) bool {
	return !inFixture(p) && !repoMeta(p) && !conventionDocs[strings.ToLower(path.Base(p))]
}

// docTarget reports whether the file at p, with file node attributes
// attrs, may be described: not generated, an image or data, a lock file,
// repository meta or a fixture.
func docTarget(p string, attrs map[string]any) bool {
	if g, _ := attrs["generated"].(bool); g {
		return false
	}
	return !nonTargetExts[strings.ToLower(path.Ext(p))] && !lockFiles[path.Base(p)] && !inFixture(p) && !repoMeta(p)
}

// repoMeta reports whether p describes the repository rather than its
// code: licences and ownership, ignore and attribute files, and issue and
// pull request templates.
func repoMeta(p string) bool {
	base := path.Base(p)
	if metaFiles[base] || strings.HasPrefix(base, "LICENSE") || strings.HasPrefix(base, "LICENCE") || strings.HasPrefix(base, ".") {
		return true
	}
	return strings.HasPrefix(p, ".github/ISSUE_TEMPLATE/") || strings.HasPrefix(p, ".github/PULL_REQUEST_TEMPLATE") ||
		strings.HasPrefix(p, ".github/DISCUSSION_TEMPLATE/") || p == ".github/pull_request_template.md"
}

// inFixture reports whether p is under a fixture directory, or inside a
// git repository kept as test data (forgejo's user2/lfs.git/objects).
func inFixture(p string) bool {
	for d := path.Dir(p); d != "." && d != "/"; d = path.Dir(d) {
		if b := path.Base(d); fixtureDirs[b] || strings.HasSuffix(b, ".git") {
			return true
		}
	}
	return false
}

// docText is a document's text and the set of its words, for scoring how
// well it names a file.
type docText struct {
	text  string
	words map[string]bool
}

func newDocText(s string) docText {
	t := docText{text: s, words: map[string]bool{}}
	for _, w := range nameWords(s) {
		t.words[w] = true
	}
	return t
}

// score is how well the text names file p: 3 for its file name, 2 for its
// stem as a word, else the share of the stem's words the text has (0 when
// they are all docLinkStopWords).
func (t docText) score(p string) float64 {
	if t.text == "" {
		return 0
	}
	base := path.Base(p)
	if strings.Contains(t.text, base) {
		return 3
	}
	st := fileStem(base)
	if len(st) > 2 && containsWord(t.text, st) {
		return 2
	}
	ws := nameWords(st)
	if len(ws) == 0 || !slices.ContainsFunc(ws, func(w string) bool { return !docLinkStopWords[w] }) {
		return 0
	}
	n := 0
	for _, w := range ws {
		if t.words[w] {
			n++
		}
	}
	return float64(n) / float64(len(ws))
}

// containsWord reports whether w occurs in s between non-alphanumeric
// characters (or the ends).
func containsWord(s, w string) bool {
	alnum := func(b byte) bool { return b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' }
	for i := 0; ; {
		j := strings.Index(s[i:], w)
		if j < 0 {
			return false
		}
		j += i
		if (j == 0 || !alnum(s[j-1])) && (j+len(w) == len(s) || !alnum(s[j+len(w)])) {
			return true
		}
		i = j + 1
	}
}

var migrationPrefix = regexp.MustCompile(`^\d+_`)

// fileStem is a file name without extensions or a migration's number
// prefix: code_layout for 00025_code_layout.sql.
func fileStem(base string) string {
	st := base
	if !strings.HasPrefix(st, ".") {
		st, _, _ = strings.Cut(st, ".")
	}
	return migrationPrefix.ReplaceAllString(st, "")
}

// nameWords splits s into lower-case words of two or more letters or
// digits, at punctuation and camelCase boundaries.
func nameWords(s string) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 1 {
			out = append(out, strings.ToLower(string(cur)))
		}
		cur = cur[:0]
	}
	var prev rune
	for _, r := range s {
		switch {
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			flush()
		case unicode.IsUpper(r) && (unicode.IsLower(prev) || unicode.IsDigit(prev)):
			flush()
			cur = append(cur, r)
		default:
			cur = append(cur, r)
		}
		prev = r
	}
	flush()
	return out
}
