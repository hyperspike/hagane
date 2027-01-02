package searchidx

import (
	"context"
	"crypto/md5" // #nosec G501 -- spreads repos over shards, as hagane_search_shard does; not for security
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"

	"github.com/blevesearch/bleve/v2"
	"github.com/blevesearch/bleve/v2/analysis/analyzer/custom"
	"github.com/blevesearch/bleve/v2/analysis/analyzer/keyword"
	"github.com/blevesearch/bleve/v2/analysis/token/lowercase"
	"github.com/blevesearch/bleve/v2/analysis/tokenizer/unicode"
	"github.com/blevesearch/bleve/v2/mapping"
	bleveindex "github.com/blevesearch/bleve_index_api"
	"github.com/google/uuid"

	pb "github.com/hyperspike/hagane/internal/searchidx/gen/searchindex/v1"
	"github.com/hyperspike/hagane/internal/store/db"
)

// version is the index's format. Raise it when the mapping or what is
// indexed changes: every replica of another version is rebuilt.
const version = 2

// ShardOf is the shard a repo's issues are in, as hagane_search_shard
// (migration 00088) works it out.
func ShardOf(repo uuid.UUID, shards int) int {
	sum := md5.Sum([]byte(repo.String())) // #nosec G401 -- spreads repos over shards, as hagane_search_shard does; not for security
	return int(binary.BigEndian.Uint32(sum[:4])>>4) % shards
}

// meta is what a shard's files say of themselves, written with each batch.
type meta struct {
	Index   uuid.UUID `json:"index"` // the database's search_index.id
	Version int       `json:"version"`
	Shards  int       `json:"shards"`
	Shard   int       `json:"shard"`
	// Every change up to (XID, Seq) is indexed.
	XID int64 `json:"xid"`
	Seq int64 `json:"seq"`
}

var metaKey = []byte("hagane")

const textAnalyzer = "hagane_text"

// The fields of an issue's document. Those a hit is ordered by are stored.
const (
	fTitle, fBody, fComments       = "title", "body", "comments"
	fRepo, fKind, fState           = "repo", "kind", "state"
	fAuthor, fAssignee, fLabel     = "author", "assignee", "label"
	fMerged, fDraft                = "merged", "draft"
	fConfidential, fOnBehalf       = "confidential", "on_behalf"
	fCreated, fUpdated             = "created", "updated"
	fCommentCount, fNumber         = "comment_count", "number"
	titleBoost, bodyBoost, cmBoost = 4.0, 1.0, 0.25
)

func newMapping() (mapping.IndexMapping, error) {
	m := bleve.NewIndexMapping()
	// No stemming and no stop words, as Postgres's simple configuration.
	if err := m.AddCustomAnalyzer(textAnalyzer, map[string]any{"type": custom.Name, "tokenizer": unicode.Name,
		"token_filters": []string{lowercase.Name}}); err != nil {
		return nil, err
	}
	m.DefaultAnalyzer = textAnalyzer
	m.ScoringModel = bleveindex.BM25Scoring
	m.StoreDynamic, m.IndexDynamic, m.DocValuesDynamic = false, false, false
	d := bleve.NewDocumentStaticMapping()
	for _, f := range []string{fTitle, fBody, fComments} {
		t := bleve.NewTextFieldMapping()
		t.Analyzer, t.Store, t.IncludeInAll, t.DocValues, t.IncludeTermVectors = textAnalyzer, false, false, false, true
		d.AddFieldMappingsAt(f, t)
	}
	for _, f := range []string{fRepo, fKind, fState, fAuthor, fAssignee, fLabel, fMerged, fDraft, fConfidential, fOnBehalf} {
		k := bleve.NewTextFieldMapping()
		k.Analyzer, k.Store, k.IncludeInAll, k.DocValues, k.IncludeTermVectors = keyword.Name, false, false, false, false
		d.AddFieldMappingsAt(f, k)
	}
	for _, f := range []string{fCreated, fUpdated, fCommentCount, fNumber} {
		n := bleve.NewNumericFieldMapping()
		n.Store, n.IncludeInAll, n.DocValues = true, false, true
		d.AddFieldMappingsAt(f, n)
	}
	m.DefaultMapping = d
	return m, nil
}

func yesNo(b bool) string {
	if b {
		return "t"
	}
	return "f"
}

func document(r db.SearchDocsRow) map[string]any {
	d := map[string]any{fTitle: r.Title, fBody: r.Body, fComments: r.CommentText, fRepo: r.RepoID.String(), fKind: r.Kind,
		fState: r.State, fLabel: r.Labels, fCreated: float64(r.CreatedAt.UnixMicro()), fUpdated: float64(r.UpdatedAt.UnixMicro()),
		fCommentCount: float64(r.Comments), fNumber: float64(r.Number),
		fConfidential: yesNo(r.Confidential)}
	if r.AuthorID != uuid.Nil {
		d[fAuthor] = r.AuthorID.String()
	}
	if r.OnBehalfOf != uuid.Nil {
		d[fOnBehalf] = r.OnBehalfOf.String()
	}
	as := make([]string, len(r.Assignees))
	for i, a := range r.Assignees {
		as[i] = a.String()
	}
	d[fAssignee] = as
	if r.Kind == "pull" {
		d[fMerged], d[fDraft] = yesNo(r.Merged), yesNo(r.Draft)
	}
	return d
}

// shard is one shard's Bleve index, on disk.
type shard struct {
	ix   bleve.Index
	meta meta
}

// createShard makes an empty index at dir, in place of whatever is there.
func createShard(dir string) (*shard, error) {
	if err := os.RemoveAll(dir); err != nil {
		return nil, err
	}
	m, err := newMapping()
	if err != nil {
		return nil, err
	}
	ix, err := bleve.New(dir, m)
	if err != nil {
		return nil, fmt.Errorf("searchidx: create %s: %w", dir, err)
	}
	return &shard{ix: ix}, nil
}

// openShard opens the index at dir if it's a finished one of want's
// database, format and shard; nil when there is none to use.
func openShard(dir string, want meta) *shard {
	if _, err := os.Stat(dir); err != nil {
		return nil
	}
	ix, err := bleve.OpenUsing(dir, map[string]any{"bolt_timeout": "2s"})
	if err != nil {
		return nil
	}
	s := &shard{ix: ix}
	b, err := ix.GetInternal(metaKey)
	if err != nil || b == nil || json.Unmarshal(b, &s.meta) != nil || s.meta.Index != want.Index ||
		s.meta.Version != want.Version || s.meta.Shards != want.Shards || s.meta.Shard != want.Shard {
		_ = ix.Close()
		return nil
	}
	return s
}

// write indexes docs, drops the issues of ids that aren't among them, and
// when m is set records that the index has got that far, all at once.
func (s *shard) write(ids []uuid.UUID, docs []db.SearchDocsRow, m *meta) error {
	b := s.ix.NewBatch()
	live := make(map[uuid.UUID]bool, len(docs))
	for _, d := range docs {
		live[d.ID] = true
		if err := b.Index(d.ID.String(), document(d)); err != nil {
			return err
		}
	}
	for _, id := range ids {
		if !live[id] {
			b.Delete(id.String())
		}
	}
	if m != nil {
		j, err := json.Marshal(m)
		if err != nil {
			return err
		}
		b.SetInternal(metaKey, j)
	}
	if err := s.ix.Batch(b); err != nil {
		return err
	}
	if m != nil {
		s.meta = *m
	}
	return nil
}

// search is the first limit hits of q in the scope's repos, in order, and
// how many match.
func (s *shard) search(ctx context.Context, q *pb.IssueQuery, sc *pb.ShardScope, limit int) ([]*pb.Hit, int64, error) {
	bq, err := s.query(q, sc)
	if err != nil {
		return nil, 0, err
	}
	req := bleve.NewSearchRequestOptions(bq, limit, 0, false)
	req.Fields = []string{fCreated, fUpdated, fCommentCount, fNumber}
	req.SortBy(sortOrder(q))
	res, err := s.ix.SearchInContext(ctx, req)
	if err != nil {
		return nil, 0, err
	}
	hits := make([]*pb.Hit, 0, len(res.Hits))
	for _, h := range res.Hits {
		id, err := uuid.Parse(h.ID)
		if err != nil {
			return nil, 0, err
		}
		n := func(f string) int64 { v, _ := h.Fields[f].(float64); return int64(v) }
		hit := &pb.Hit{Id: id[:], CreatedUs: n(fCreated), UpdatedUs: n(fUpdated), Comments: n(fCommentCount), Number: n(fNumber)}
		if q.Text != "" {
			hit.Score = h.Score
		}
		hits = append(hits, hit)
	}
	return hits, int64(res.Total), nil // #nosec G115 -- a count of hits
}

// sortOrder is q's order in a shard; less is the same between shards.
func sortOrder(q *pb.IssueQuery) []string {
	sign := ""
	if q.Descending {
		sign = "-"
	}
	var by []string
	switch q.Sort {
	case "best-match":
		by = []string{"-_score"}
	case "updated":
		by = []string{sign + fUpdated}
	case "comments":
		by = []string{sign + fCommentCount}
	case "created":
		by = []string{sign + fCreated}
	}
	return append(by, "-"+fCreated, "-"+fNumber, "_id")
}
