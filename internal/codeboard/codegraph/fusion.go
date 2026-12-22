package codegraph

import (
	"cmp"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// rrfK is the Reciprocal Rank Fusion constant, as in memory search
// (docs/decisions/retrieval-scoring.md). See docs/decisions/code-search-fusion.md.
const rrfK = 60

// rrf is one retriever's contribution for a 1-based rank.
func rrf(rank int) float64 { return 1 / float64(rrfK+rank) }

// nameWeight is how much the name list counts against the vector list.
// Below 1, a node matched by name alone ranks after every vector match in
// the top 15 or so, and a name match lifts a vector match. Measured in
// docs/decisions/code-search-fusion.md: 0.5 and 0.25 gave the same results,
// and 1 let common words in descriptive queries crowd out vector matches.
const nameWeight = 0.5

// nameMatch is a node matched by name by one or more query terms.
type nameMatch struct {
	node db.CodeNode
	// terms counts the query terms whose name matches include the node.
	terms int
	// best is its best match quality (0 exact, 1 prefix, 2 substring), and
	// term the first term that reached it.
	best int32
	term string
}

// mergeNames merges each term's name matches (FindCodeNodes rows, one slice
// per term) into one list: nodes more terms matched first, then better
// matches, then higher degree, then key. One list, not one per term, so a
// query of eight words does not outweigh the vector list eight to one.
func mergeNames(perTerm [][]db.FindCodeNodesRow, terms []string) []nameMatch {
	by := map[uuid.UUID]int{}
	var out []nameMatch
	for i, rows := range perTerm {
		for _, r := range rows {
			j, ok := by[r.CodeNode.ID]
			if !ok {
				by[r.CodeNode.ID] = len(out)
				out = append(out, nameMatch{node: r.CodeNode, terms: 1, best: r.MatchRank, term: terms[i]})
				continue
			}
			x := &out[j]
			x.terms++
			if r.MatchRank < x.best {
				x.best, x.term = r.MatchRank, terms[i]
			}
		}
	}
	slices.SortFunc(out, func(a, b nameMatch) int {
		if c := cmp.Compare(b.terms, a.terms); c != 0 {
			return c
		}
		if c := cmp.Compare(a.best, b.best); c != 0 {
			return c
		}
		if c := cmp.Compare(b.node.Degree, a.node.Degree); c != 0 {
			return c
		}
		return strings.Compare(a.node.Key, b.node.Key)
	})
	return out
}

// nameRanks gives merged name matches their 1-based ranks. Matches as good
// as each other (as many terms, the same quality) share a rank, as tied
// scores do in memory search, so degree does not decide between two exact
// matches; the final tie-break does.
func nameRanks(ms []nameMatch) []int {
	ranks := make([]int, len(ms))
	for i, m := range ms {
		if i > 0 && m.terms == ms[i-1].terms && m.best == ms[i-1].best {
			ranks[i] = ranks[i-1]
		} else {
			ranks[i] = i + 1
		}
	}
	return ranks
}

// fused is one node's Reciprocal Rank Fusion over several ranked lists.
type fused struct {
	node  db.CodeNode
	score float64
	// best is the node's best rank in any list, and match the list it came
	// from (the first such list on a tie).
	best  int
	match string
	// similarity is the node's cosine similarity, when the vector list
	// returned it.
	similarity *float64
}

// fusion accumulates ranked lists in the order they are added.
type fusion struct {
	byID  map[uuid.UUID]*fused
	order []uuid.UUID
}

func newFusion() *fusion { return &fusion{byID: map[uuid.UUID]*fused{}} }

// add records n at a 1-based rank in the list named match, its
// contribution multiplied by weight.
func (f *fusion) add(n db.CodeNode, rank int, match string, weight float64) *fused {
	x := f.byID[n.ID]
	if x == nil {
		x = &fused{node: n, best: rank, match: match}
		f.byID[n.ID] = x
		f.order = append(f.order, n.ID)
	} else if rank < x.best {
		x.best, x.match = rank, match
	}
	x.score += weight * rrf(rank)
	return x
}

// addNames adds merged name matches as one list at nameWeight; each node's
// match is the term that matched it best.
func (f *fusion) addNames(ms []nameMatch) {
	for i, r := range nameRanks(ms) {
		f.add(ms[i].node, r, ms[i].term, nameWeight)
	}
}

// addSemantic adds vector matches, most similar first, as a list named
// "semantic".
func (f *fusion) addSemantic(hits []semanticMatch) {
	for i, h := range hits {
		x := f.add(h.node, i+1, "semantic", 1)
		s := h.similarity
		x.similarity = &s
	}
}

// results returns the fused nodes, each score multiplied by weight (nil for
// 1), best first; ties go to the higher degree, then the key, so equal
// inputs always give the same order.
func (f *fusion) results(weight func(db.CodeNode) float64) []fused {
	out := make([]fused, 0, len(f.order))
	for _, id := range f.order {
		x := *f.byID[id]
		if weight != nil {
			x.score *= weight(x.node)
		}
		out = append(out, x)
	}
	sortFused(out)
	return out
}

func sortFused(xs []fused) {
	slices.SortFunc(xs, func(a, b fused) int {
		if c := cmp.Compare(b.score, a.score); c != 0 {
			return c
		}
		if c := cmp.Compare(b.node.Degree, a.node.Degree); c != 0 {
			return c
		}
		return strings.Compare(a.node.Key, b.node.Key)
	})
}
