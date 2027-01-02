package export

import (
	"archive/zip"
	"cmp"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// Wiki writes a zip of plain Markdown articles that an agent or a person
// can crawl from index.md, as graphify's wiki export does: one article per
// community (its key members, files and linked communities) and one per
// top hub (where it is, what it depends on and what uses it), all linked
// with relative Markdown links. Article paths are generated from numbers
// and sanitised names, never taken from the graph, and every untrusted
// string is escaped text or a code span.
const (
	wikiHubs          = 100 // hub articles
	wikiCommunities   = 500 // community articles
	wikiMembers       = 30  // key members per community article
	wikiFiles         = 200 // files per community article
	wikiLinked        = 30  // linked communities per community article
	wikiNeighbors     = 50  // depends on / used by per hub article
	wikiIndexHubs     = 50  // hubs listed in the index
	wikiNameSegment   = 60  // bytes of a name in a hub article's file name
	wikiStructuralOut = "contains"
)

type wikiNode struct {
	key, name, kind, file string
	sig                   string
	line, degree          int
	hub                   float32
	community             int // -1 for none
	test                  bool
}

type wikiLink struct {
	kind  string
	other int32
}

type wikiSink struct {
	w           io.Writer
	g           codegraph.Graph
	communities []codegraph.Community
	nodes       []wikiNode
	index       map[string]int32
	edges       int
	edgesBegun  bool
	// sigs holds signatures until the hubs are chosen; only theirs are kept.
	sigs map[string]string

	hubs    []int32          // node indexes of hub articles, best first
	hubPage map[int32]string // node index -> article path
	out     map[int32][]wikiLink
	in      map[int32][]wikiLink
	outN    map[int32]int
	inN     map[int32]int
	between map[[2]int]int // community pair (a < b) -> edges
}

func newWiki(w io.Writer) *wikiSink {
	return &wikiSink{w: w, index: map[string]int32{}, hubPage: map[int32]string{}, out: map[int32][]wikiLink{},
		in: map[int32][]wikiLink{}, outN: map[int32]int{}, inN: map[int32]int{}, between: map[[2]int]int{},
		sigs: map[string]string{}}
}

func (s *wikiSink) Begin(g codegraph.Graph) error {
	s.g = g
	return nil
}

func (s *wikiSink) Communities(cs []codegraph.Community) error {
	s.communities = cs
	return nil
}

func (s *wikiSink) Node(n codegraph.NodeView) error {
	if s.edgesBegun {
		return errOrder
	}
	wn := wikiNode{key: n.Key, name: clip(n.Name), kind: clip(n.Kind), file: clip(n.File), line: n.StartLine,
		degree: n.Degree, community: -1, test: n.Test != nil}
	if finite(n.HubScore) {
		wn.hub = *n.HubScore
	}
	if n.Community != nil {
		wn.community = *n.Community
	}
	if n.Signature != "" && wn.hub > 0 {
		s.sigs[n.Key] = clip(n.Signature)
	}
	i := len(s.nodes)
	if i >= math.MaxInt32 {
		return errTooManyNodes
	}
	s.index[n.Key] = int32(i)
	s.nodes = append(s.nodes, wn)
	return nil
}

// begin picks the hub articles once every node has arrived.
func (s *wikiSink) begin() {
	if s.edgesBegun {
		return
	}
	s.edgesBegun = true
	var cand []int32
	for i, n := range s.nodes {
		if n.hub > 0 && n.kind != "file" && !n.test {
			cand = append(cand, int32(i))
		}
	}
	slices.SortStableFunc(cand, func(a, b int32) int {
		if c := cmp.Compare(s.nodes[b].hub, s.nodes[a].hub); c != 0 {
			return c
		}
		return cmp.Compare(s.nodes[b].degree, s.nodes[a].degree)
	})
	s.hubs = cand[:min(wikiHubs, len(cand))]
	for _, i := range s.hubs {
		s.nodes[i].sig = s.sigs[s.nodes[i].key]
	}
	s.sigs = nil
	for rank, i := range s.hubs {
		s.hubPage[i] = fmt.Sprintf("hubs/%03d-%s.md", rank+1, wikiSlug(s.nodes[i].name))
	}
}

func (s *wikiSink) Edge(e codegraph.EdgeView) error {
	s.begin()
	a, ok1 := s.index[e.Src]
	b, ok2 := s.index[e.Dst]
	if !ok1 || !ok2 || a == b {
		return nil
	}
	s.edges++
	if ca, cb := s.nodes[a].community, s.nodes[b].community; ca >= 0 && cb >= 0 && ca != cb {
		s.between[[2]int{min(ca, cb), max(ca, cb)}]++
	}
	if e.Kind == wikiStructuralOut {
		return nil
	}
	if _, ok := s.hubPage[a]; ok {
		s.outN[a]++
		if len(s.out[a]) < wikiNeighbors {
			s.out[a] = append(s.out[a], wikiLink{e.Kind, b})
		}
	}
	if _, ok := s.hubPage[b]; ok {
		s.inN[b]++
		if len(s.in[b]) < wikiNeighbors {
			s.in[b] = append(s.in[b], wikiLink{e.Kind, a})
		}
	}
	return nil
}

func (s *wikiSink) End(truncated bool) error {
	s.begin()
	o := newOut(s.w)
	zw := zip.NewWriter(o.w)
	put := func(name, body string) error {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: "wiki/" + name, Method: zip.Deflate})
		if err != nil {
			return err
		}
		_, err = io.WriteString(w, body)
		return err
	}
	comms := s.communities
	if len(comms) > wikiCommunities {
		comms = comms[:wikiCommunities]
	}
	commPage := map[int]string{}
	for _, c := range comms {
		commPage[c.ID] = "communities/" + strconv.Itoa(c.ID) + ".md"
	}
	if err := put("index.md", s.indexPage(comms, commPage, truncated)); err != nil {
		return err
	}
	members := map[int][]int32{}
	for i, n := range s.nodes {
		if n.community >= 0 {
			members[n.community] = append(members[n.community], int32(i))
		}
	}
	for _, c := range comms {
		if err := put(commPage[c.ID], s.communityPage(c, members[c.ID], commPage)); err != nil {
			return err
		}
	}
	for _, i := range s.hubs {
		if err := put(s.hubPage[i], s.hubArticle(i, commPage)); err != nil {
			return err
		}
	}
	if err := zw.Close(); err != nil {
		return err
	}
	return o.flush()
}

func (s *wikiSink) indexPage(comms []codegraph.Community, commPage map[int]string, truncated bool) string {
	var b strings.Builder
	b.WriteString("# " + mdText(s.g.Repo) + " code wiki\n\n")
	b.WriteString("Generated by Codeboard from the code graph of " + mdCode(s.g.Repo))
	if s.g.Ref != "" {
		b.WriteString(", ref " + mdCode(s.g.Ref))
	}
	if s.g.HeadCommit != "" {
		b.WriteString(", commit " + mdCode(s.g.HeadCommit))
	}
	b.WriteString(". Communities are groups of code more connected to each other than to the rest; hubs are " +
		"what the most code depends on (PageRank over dependency edges).\n\n")
	fmt.Fprintf(&b, "%d nodes, %d edges, %d communities.\n\n", len(s.nodes), s.edges, len(s.communities))
	if truncated {
		b.WriteString("**Truncated:** the export stopped at the node limit, so some code is missing.\n\n")
	}
	if len(comms) < len(s.communities) {
		fmt.Fprintf(&b, "The %d largest communities have articles.\n\n", len(comms))
	}
	b.WriteString("## Communities\n\n")
	if len(comms) == 0 {
		b.WriteString("None yet: the graph worker has not analysed this graph.\n\n")
	}
	for _, c := range comms {
		fmt.Fprintf(&b, "- [%s](%s): %d nodes in %d files\n", mdText(communityTitle(c)), commPage[c.ID], c.Size, c.Files)
	}
	b.WriteString("\n## Hubs\n\n")
	for _, i := range s.hubs[:min(wikiIndexHubs, len(s.hubs))] {
		n := s.nodes[i]
		fmt.Fprintf(&b, "- [%s](%s) (%s) in %s\n", mdText(n.name), s.hubPage[i], mdText(n.kind), mdCode(n.file))
	}
	return b.String()
}

func communityTitle(c codegraph.Community) string {
	if c.Label != "" {
		return "Community " + strconv.Itoa(c.ID) + ": " + c.Label
	}
	return "Community " + strconv.Itoa(c.ID)
}

// link is a Markdown link from an article in a subfolder to node i: its
// hub article if it has one, else its community's, else just its name.
func (s *wikiSink) link(i int32, commPage map[int]string) string {
	n := s.nodes[i]
	if p, ok := s.hubPage[i]; ok {
		return "[" + mdText(n.name) + "](../" + p + ")"
	}
	text := mdCode(n.name)
	if p, ok := commPage[n.community]; ok {
		text += " ([community " + strconv.Itoa(n.community) + "](../" + p + "))"
	}
	return text
}

func (s *wikiSink) location(n wikiNode) string {
	if n.file == "" {
		return ""
	}
	if n.line > 0 {
		return mdCode(n.file + ":" + strconv.Itoa(n.line))
	}
	return mdCode(n.file)
}

func (s *wikiSink) communityPage(c codegraph.Community, members []int32, commPage map[int]string) string {
	var b strings.Builder
	b.WriteString("# " + mdText(communityTitle(c)) + "\n\n")
	b.WriteString("[Index](../index.md)\n\n")
	fmt.Fprintf(&b, "%d nodes in %d files", c.Size, c.Files)
	if c.Directory != "" {
		b.WriteString(", mostly under " + mdCode(c.Directory))
	}
	b.WriteString(".\n\n## Key members\n\n")
	key := slices.Clone(members)
	slices.SortStableFunc(key, func(a, x int32) int {
		if c := cmp.Compare(s.nodes[x].hub, s.nodes[a].hub); c != 0 {
			return c
		}
		return cmp.Compare(s.nodes[x].degree, s.nodes[a].degree)
	})
	listed := 0
	for _, i := range key {
		n := s.nodes[i]
		if n.kind == "file" {
			continue
		}
		if listed == wikiMembers {
			break
		}
		listed++
		b.WriteString("- " + s.link(i, commPage) + " (" + mdText(n.kind) + ")")
		if loc := s.location(n); loc != "" {
			b.WriteString(" at " + loc)
		}
		b.WriteString("\n")
	}
	files := map[string]int{}
	for _, i := range members {
		if n := s.nodes[i]; n.file != "" && n.kind != "file" {
			files[n.file]++
		}
	}
	paths := sortedKeys(files)
	slices.SortStableFunc(paths, func(a, x string) int { return cmp.Compare(files[x], files[a]) })
	b.WriteString("\n## Files\n\n")
	for _, p := range paths[:min(wikiFiles, len(paths))] {
		fmt.Fprintf(&b, "- %s: %d symbols\n", mdCode(p), files[p])
	}
	if len(paths) > wikiFiles {
		fmt.Fprintf(&b, "- and %d more files\n", len(paths)-wikiFiles)
	}
	type linked struct{ id, edges int }
	var links []linked
	for pair, n := range s.between {
		switch c.ID {
		case pair[0]:
			links = append(links, linked{pair[1], n})
		case pair[1]:
			links = append(links, linked{pair[0], n})
		}
	}
	slices.SortFunc(links, func(a, x linked) int {
		if c := cmp.Compare(x.edges, a.edges); c != 0 {
			return c
		}
		return cmp.Compare(a.id, x.id)
	})
	if len(links) > 0 {
		b.WriteString("\n## Linked communities\n\n")
		labels := map[int]codegraph.Community{}
		for _, o := range s.communities {
			labels[o.ID] = o
		}
		for _, l := range links[:min(wikiLinked, len(links))] {
			title := mdText(communityTitle(labels[l.id]))
			if labels[l.id].ID != l.id {
				title = mdText("Community " + strconv.Itoa(l.id))
			}
			if p, ok := commPage[l.id]; ok {
				title = "[" + title + "](../" + p + ")"
			}
			fmt.Fprintf(&b, "- %s: %d edges\n", title, l.edges)
		}
	}
	return b.String()
}

func (s *wikiSink) hubArticle(i int32, commPage map[int]string) string {
	n := s.nodes[i]
	var b strings.Builder
	b.WriteString("# " + mdText(n.name) + "\n\n")
	b.WriteString("[Index](../index.md)\n\n")
	b.WriteString("- Kind: " + mdText(n.kind) + "\n")
	b.WriteString("- Key: " + mdCode(n.key) + "\n")
	if loc := s.location(n); loc != "" {
		b.WriteString("- Location: " + loc + "\n")
	}
	if n.sig != "" {
		b.WriteString("- Signature: " + mdCode(n.sig) + "\n")
	}
	if p, ok := commPage[n.community]; ok {
		b.WriteString("- Community: [" + strconv.Itoa(n.community) + "](../" + p + ")\n")
	}
	fmt.Fprintf(&b, "- Hub score: %s (1 is the average node); %d edges\n",
		strconv.FormatFloat(float64(n.hub), 'f', 3, 32), n.degree)
	section := func(title string, links []wikiLink, total int) {
		if total == 0 {
			return
		}
		b.WriteString("\n## " + title + "\n\n")
		for _, l := range links {
			b.WriteString("- " + mdText(l.kind) + " " + s.link(l.other, commPage) + "\n")
		}
		if total > len(links) {
			fmt.Fprintf(&b, "- and %d more\n", total-len(links))
		}
	}
	section("Depends on", s.out[i], s.outN[i])
	section("Used by", s.in[i], s.inN[i])
	return b.String()
}

// wikiSlug is name reduced to [a-z0-9_-] for a file name, at most
// wikiNameSegment bytes; "node" when nothing is left.
func wikiSlug(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
		if b.Len() >= wikiNameSegment {
			break
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		return "node"
	}
	return slug
}
