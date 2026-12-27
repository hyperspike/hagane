package server

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/cache"
)

// Contributor graphs (docs/design/everyday.md, D7): a year of the default
// branch's commits by week, walked once per head and kept in the results
// cache. What is kept is by address; who an address is, and whether the
// reader may see them, is read on each request.

const (
	statWeeks   = 53
	statMaxWalk = 20000
	statAuthors = 100
)

type statAuthor struct {
	Email   string  `json:"e"`
	Name    string  `json:"n"`
	Commits int64   `json:"c"`
	Weeks   []int64 `json:"w"`
}

type contributorWalk struct {
	Start     time.Time    `json:"s"`
	Weeks     []int64      `json:"w"`
	Authors   []statAuthor `json:"a"`
	Truncated bool         `json:"t"`
}

var contributorKind = cache.JSON[contributorWalk]("contributors", 1, 7*24*time.Hour)

// weekOf is the Monday, UTC, of t's week.
func weekOf(t time.Time) time.Time {
	t = t.UTC()
	d := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	return d.AddDate(0, 0, -((int(d.Weekday()) + 6) % 7))
}

func (s *Server) walkContributors(ctx context.Context, r *repoRow, head string, now time.Time) (contributorWalk, error) {
	start := weekOf(now).AddDate(0, 0, -7*(statWeeks-1))
	w := contributorWalk{Start: start, Weeks: make([]int64, statWeeks)}
	by := map[string]*statAuthor{}
	token, seen := "", 0
	for {
		cs, next, err := s.git.CommitsSince(ctx, r.key(), head, start.Add(-time.Second), token, 1000)
		if err != nil {
			return w, err
		}
		for _, c := range cs {
			i := int(weekOf(c.Author.Date).Sub(start).Hours() / (24 * 7))
			if i < 0 || i >= statWeeks {
				continue
			}
			w.Weeks[i]++
			k := strings.ToLower(c.Author.Email)
			if k == "" {
				k = "name:" + c.Author.Name
			}
			a := by[k]
			if a == nil {
				// The walk is newest first: the first name seen is the newest.
				a = &statAuthor{Email: k, Name: c.Author.Name, Weeks: make([]int64, statWeeks)}
				by[k] = a
			}
			a.Commits++
			a.Weeks[i]++
		}
		if seen += len(cs); next == "" {
			break
		}
		if seen >= statMaxWalk {
			w.Truncated = true
			break
		}
		token = next
	}
	for _, a := range by {
		w.Authors = append(w.Authors, *a)
	}
	slices.SortFunc(w.Authors, func(a, b statAuthor) int {
		if a.Commits != b.Commits {
			return int(b.Commits - a.Commits)
		}
		return strings.Compare(a.Email, b.Email)
	})
	if len(w.Authors) > statAuthors {
		w.Authors = w.Authors[:statAuthors]
	}
	return w, nil
}

func (s *Server) GetContributorStats(ctx context.Context, _ api.GetContributorStatsRequestObject) (api.GetContributorStatsResponseObject, error) {
	r := s.repoFrom(ctx)
	out := api.ContributorStats{Weeks: []api.WeekCount{}, Authors: []api.ContributorAuthor{}}
	head, ok, err := s.git.Branch(ctx, r.key(), r.DefaultBranch)
	if err != nil {
		return nil, gitError(err)
	}
	now := s.now()
	if !ok { // empty: a year of empty weeks
		start := weekOf(now).AddDate(0, 0, -7*(statWeeks-1))
		for i := range statWeeks {
			out.Weeks = append(out.Weeks, api.WeekCount{Week: weekDate(start.AddDate(0, 0, 7*i))})
		}
		return api.GetContributorStats200JSONResponse(out), nil
	}
	// The week is in the key, so a graph moves on when a week ends even if
	// the branch didn't.
	key := r.ID + ":" + head + ":" + weekOf(now).Format(time.DateOnly)
	w, err := cache.Get(ctx, s.results, contributorKind, key, func(ctx context.Context) (contributorWalk, error) {
		return s.walkContributors(ctx, r, head, now)
	})
	if err != nil {
		return nil, gitError(err)
	}
	out.CommitId, out.Truncated = head, w.Truncated
	for i, n := range w.Weeks {
		out.Weeks = append(out.Weeks, api.WeekCount{Week: weekDate(w.Start.AddDate(0, 0, 7*i)), Commits: n})
	}
	addrs := make([]string, 0, len(w.Authors))
	for _, a := range w.Authors {
		if !strings.HasPrefix(a.Email, "name:") {
			addrs = append(addrs, a.Email)
		}
	}
	people, err := q(ctx).PeopleByEmail(ctx, addrs)
	if err != nil {
		return nil, internalError(err)
	}
	who := map[string]uuid.UUID{}
	ids := idSet{}
	for _, p := range people {
		who[p.Email] = p.PrincipalID
		ids.add(&p.PrincipalID)
	}
	by, err := refs(ctx, ids.list())
	if err != nil {
		return nil, internalError(err)
	}
	for _, a := range w.Authors {
		x := api.ContributorAuthor{Name: a.Name, Commits: a.Commits, Weeks: a.Weeks}
		if id, ok := who[a.Email]; ok {
			if ref, ok := by[id]; ok {
				x.User = ref
			}
		}
		out.Authors = append(out.Authors, x)
	}
	return api.GetContributorStats200JSONResponse(out), nil
}

func weekDate(t time.Time) openapi_types.Date { return openapi_types.Date{Time: t} }
