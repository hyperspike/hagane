package searchidx

import (
	"strings"

	"github.com/blevesearch/bleve/v2"
	"github.com/blevesearch/bleve/v2/search/query"
	"github.com/google/uuid"

	pb "github.com/hyperspike/hagane/internal/searchidx/gen/searchindex/v1"
)

// term is a word or a quoted phrase of a search, or one it excludes.
type term struct {
	text string
	not  bool
}

// parseText reads text as Postgres's websearch_to_tsquery does: words all
// of which must match, "quoted phrases", -excluded, and or between
// alternatives, which binds loosest.
func parseText(text string) [][]term {
	var out [][]term
	var all []term
	for text = strings.TrimSpace(text); text != ""; text = strings.TrimSpace(text) {
		t := term{}
		if text[0] == '-' {
			t.not, text = true, text[1:]
		}
		if strings.HasPrefix(text, `"`) {
			t.text, text, _ = strings.Cut(text[1:], `"`)
		} else {
			i := strings.IndexAny(text, " \t\r\n\"")
			if i < 0 {
				i = len(text)
			}
			t.text, text = text[:i], text[i:]
			if !t.not && strings.EqualFold(t.text, "or") {
				if len(all) > 0 {
					out, all = append(out, all), nil
				}
				continue
			}
		}
		if strings.TrimSpace(t.text) != "" {
			all = append(all, t)
		}
	}
	if len(all) > 0 {
		out = append(out, all)
	}
	return out
}

// textQuery matches text in an issue's title, body and comments taken
// together. A title's match counts most, a comment's least.
func (s *shard) textQuery(text string) query.Query {
	an := s.ix.Mapping().AnalyzerNamed(textAnalyzer)
	var alternatives []query.Query
	for _, group := range parseText(text) {
		b := bleve.NewBooleanQuery()
		must, not := 0, 0
		for _, t := range group {
			if len(an.Analyze([]byte(t.text))) == 0 { // punctuation alone
				continue
			}
			var in []query.Query
			for _, f := range []struct {
				name  string
				boost float64
			}{{fTitle, titleBoost}, {fBody, bodyBoost}, {fComments, cmBoost}} {
				p := bleve.NewMatchPhraseQuery(t.text)
				p.SetField(f.name)
				p.SetBoost(f.boost)
				in = append(in, p)
			}
			if t.not {
				b.AddMustNot(bleve.NewDisjunctionQuery(in...))
				not++
			} else {
				b.AddMust(bleve.NewDisjunctionQuery(in...))
				must++
			}
		}
		switch {
		case must > 0:
			alternatives = append(alternatives, b)
		case not > 0: // only exclusions: everything else
			b.AddMust(bleve.NewMatchAllQuery())
			alternatives = append(alternatives, b)
		}
	}
	switch len(alternatives) {
	case 0:
		return bleve.NewMatchNoneQuery()
	case 1:
		return alternatives[0]
	}
	return bleve.NewDisjunctionQuery(alternatives...)
}

func is(field, value string) query.Query {
	q := bleve.NewTermQuery(value)
	q.SetField(field)
	return q
}

// visible matches the issues that confidentiality lets the scope's viewer
// see, as hagane_sees_confidential says.
func visible(q *pb.IssueQuery, sc *pb.ShardScope) (query.Query, error) {
	any := []query.Query{is(fConfidential, yesNo(false))}
	add := func(repos [][]byte, own ...string) error {
		in, err := inRepos("issue", repos)
		if err != nil || in == nil {
			return err
		}
		if len(own) == 0 {
			any = append(any, in)
			return nil
		}
		if len(q.Viewer) == 0 {
			return nil
		}
		id, err := uuid.FromBytes(q.Viewer)
		if err != nil {
			return err
		}
		var who []query.Query
		for _, f := range own {
			who = append(who, is(f, id.String()))
		}
		any = append(any, bleve.NewConjunctionQuery(in, bleve.NewDisjunctionQuery(who...)))
		return nil
	}
	if err := add(sc.ConfidentialRepos); err != nil {
		return nil, err
	}
	if err := add(sc.AuthorRepos, fAuthor, fOnBehalf); err != nil {
		return nil, err
	}
	if err := add(sc.AssigneeRepos, fAssignee); err != nil {
		return nil, err
	}
	return bleve.NewDisjunctionQuery(any...), nil
}

// inRepos matches kind's documents in repos; nil when there are none.
func inRepos(kind string, repos [][]byte) (query.Query, error) {
	if len(repos) == 0 {
		return nil, nil
	}
	any := make([]query.Query, len(repos))
	for i, r := range repos {
		id, err := uuid.FromBytes(r)
		if err != nil {
			return nil, err
		}
		any[i] = is(fRepo, id.String())
	}
	return bleve.NewConjunctionQuery(is(fKind, kind), bleve.NewDisjunctionQuery(any...)), nil
}

// query is q in the scope's repos. Everything but the text is a filter,
// which doesn't score.
func (s *shard) query(q *pb.IssueQuery, sc *pb.ShardScope) (query.Query, error) {
	var kinds []query.Query
	for _, k := range []struct {
		kind  string
		repos [][]byte
	}{{"issue", sc.Repos}, {"pull", sc.PullRepos}} {
		if q.Kind != "" && q.Kind != k.kind {
			continue
		}
		in, err := inRepos(k.kind, k.repos)
		if err != nil {
			return nil, err
		}
		if in != nil {
			kinds = append(kinds, in)
		}
	}
	if len(kinds) == 0 {
		return bleve.NewMatchNoneQuery(), nil
	}
	seen, err := visible(q, sc)
	if err != nil {
		return nil, err
	}
	filter := []query.Query{bleve.NewDisjunctionQuery(kinds...), seen}
	if q.Confidential != nil {
		filter = append(filter, is(fConfidential, yesNo(*q.Confidential)))
	}
	if q.State != "" {
		filter = append(filter, is(fState, q.State))
	}
	if q.Merged != nil {
		filter = append(filter, is(fMerged, yesNo(*q.Merged)))
	}
	if q.Draft != nil {
		filter = append(filter, is(fDraft, yesNo(*q.Draft)))
	}
	for _, p := range []struct {
		field string
		id    []byte
	}{{fAuthor, q.Author}, {fAssignee, q.Assignee}} {
		if len(p.id) == 0 {
			continue
		}
		id, err := uuid.FromBytes(p.id)
		if err != nil {
			return nil, err
		}
		filter = append(filter, is(p.field, id.String()))
	}
	for _, l := range q.Labels {
		filter = append(filter, is(fLabel, l))
	}
	b := bleve.NewBooleanQuery()
	b.AddFilter(bleve.NewConjunctionQuery(filter...))
	if q.Text == "" {
		b.AddMust(bleve.NewMatchAllQuery())
	} else {
		b.AddMust(s.textQuery(q.Text))
	}
	return b, nil
}
