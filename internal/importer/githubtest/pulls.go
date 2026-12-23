package githubtest

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Pull is what a pull request has that an issue hasn't.
type Pull struct {
	Draft            bool
	MergedAt         *time.Time
	MergedBy         Account
	MergeCommit      string
	HeadRef, HeadSHA string
	BaseRef, BaseSHA string
	HeadRepo         string // a fork's owner/name; "" is the repo itself
	ForkGone         bool
	Reviewers        []Account
	Reviews          []*Review
	Threads          []*Thread
}

// Review is one on a pull request.
type Review struct {
	ID, State, Body, Commit string
	By                      Account
	At                      time.Time
	Reactions               int
	// For DISMISSED: what it was, by whom it went, and why.
	Was         string
	DismissedBy Account
	Why         string
}

// Thread is one about lines of a diff.
type Thread struct {
	ID, Path, Hunk           string
	Line, Start              int // 0 once it is outdated
	OriginalLine, OriginalAt int
	OriginalCommit           string
	Left, Resolved, File     bool
	ResolvedBy               Account
	Comments                 []*LineComment
}

// LineComment is one in a thread.
type LineComment struct {
	ID, Body, Review string
	By               Account
	At               time.Time
	Pending          bool
}

// Event is one in a timeline, with GraphQL's name for its type, and the
// fields that type has.
type Event struct {
	Type   string
	At     time.Time
	By     Account
	Fields map[string]any
}

// Someone is an account as GraphQL gives one.
func (s *Server) Someone(a Account) any {
	if a.ID == 0 {
		return nil
	}
	t := "User"
	if strings.HasSuffix(a.Login, "[bot]") { // REST has this, and GraphQL a type
		t = "Bot"
	}
	return map[string]any{"__typename": t, "databaseId": a.ID, "login": strings.TrimSuffix(a.Login, "[bot]"), "url": s.URL + "/" + a.Login}
}

func oid(s string) any {
	if s == "" {
		return nil
	}
	return map[string]any{"oid": s}
}

func orNull(n int) any {
	if n == 0 {
		return nil
	}
	return n
}

// connection is a page of a list, from the one after says.
func connection[T any](all []T, after string, each func(T) any) map[string]any {
	from, _ := strconv.Atoi(after)
	to := min(from+PageSize, len(all))
	nodes := []any{}
	for _, x := range all[from:to] {
		nodes = append(nodes, each(x))
	}
	return map[string]any{"totalCount": len(all), "pageInfo": map[string]any{"hasNextPage": to < len(all), "endCursor": fmt.Sprint(to)}, "nodes": nodes}
}

func (s *Server) reviews(p *Pull, after string) map[string]any {
	return connection(p.Reviews, after, func(v *Review) any {
		return map[string]any{"id": v.ID, "state": v.State, "body": v.Body, "submittedAt": v.At, "createdAt": v.At, "updatedAt": v.At, "author": s.Someone(v.By),
			"commit": oid(v.Commit), "reactions": map[string]any{"totalCount": v.Reactions}}
	})
}

func (s *Server) comments(t *Thread, after string) map[string]any {
	return connection(t.Comments, after, func(c *LineComment) any {
		state := "SUBMITTED"
		if c.Pending {
			state = "PENDING"
		}
		return map[string]any{"id": c.ID, "state": state, "body": c.Body, "createdAt": c.At, "updatedAt": c.At, "author": s.Someone(c.By), "commit": oid(t.OriginalCommit),
			"originalCommit": oid(t.OriginalCommit), "pullRequestReview": map[string]any{"id": c.Review}, "reactions": map[string]any{"totalCount": 0}}
	})
}

func (s *Server) threads(p *Pull, after string) map[string]any {
	return connection(p.Threads, after, func(t *Thread) any {
		side, subject := "RIGHT", "LINE"
		if t.Left {
			side = "LEFT"
		}
		if t.File {
			subject = "FILE"
		}
		return map[string]any{"id": t.ID, "path": t.Path, "line": orNull(t.Line), "startLine": orNull(t.Start), "originalLine": orNull(t.OriginalLine), "originalStartLine": orNull(t.OriginalAt),
			"diffSide": side, "startDiffSide": nil, "isResolved": t.Resolved, "isOutdated": t.Line == 0 && !t.File, "subjectType": subject, "resolvedBy": s.Someone(t.ResolvedBy),
			"first": map[string]any{"nodes": []any{map[string]any{"diffHunk": t.Hunk}}}, "comments": s.comments(t, "")}
	})
}

func (s *Server) pull(x *Repo, i *Issue) any {
	p := i.Pull
	var head any = map[string]any{"nameWithOwner": x.FullName}
	if p.ForkGone {
		head = nil
	} else if p.HeadRepo != "" {
		head = map[string]any{"nameWithOwner": p.HeadRepo}
	}
	asked, gone := []any{}, []any{}
	for _, a := range p.Reviewers {
		asked = append(asked, map[string]any{"requestedReviewer": s.Someone(a)})
	}
	for _, v := range p.Reviews {
		if v.State == "DISMISSED" {
			gone = append(gone, map[string]any{"createdAt": v.At.Add(time.Hour), "actor": s.Someone(v.DismissedBy), "dismissalMessage": v.Why, "previousReviewState": v.Was, "review": map[string]any{"id": v.ID}})
		}
	}
	return map[string]any{"id": i.node(), "isDraft": p.Draft, "mergedAt": p.MergedAt, "mergedBy": s.Someone(p.MergedBy), "mergeCommit": oid(p.MergeCommit),
		"headRefName": p.HeadRef, "headRefOid": p.HeadSHA, "baseRefName": p.BaseRef, "baseRefOid": p.BaseSHA, "isCrossRepository": p.HeadRepo != "" || p.ForkGone,
		"headRepository": head, "reviewRequests": map[string]any{"nodes": asked}, "reviews": s.reviews(p, ""), "reviewThreads": s.threads(p, ""), "dismissals": map[string]any{"nodes": gone}}
}

func (s *Server) events(i *Issue, after string) map[string]any {
	return connection(i.Events, after, func(e Event) any {
		out := map[string]any{"__typename": e.Type, "createdAt": e.At, "actor": s.Someone(e.By)}
		for k, v := range e.Fields {
			if a, ok := v.(Account); ok {
				v = s.Someone(a)
			}
			out[k] = v
		}
		return out
	})
}

// about answers a question about nodes: pull requests, timelines, or the
// rest of one of their lists.
func (s *Server) about(bearer, query string, ids []string, id, after string) (map[string]any, bool) {
	type found struct {
		x *Repo
		i *Issue
	}
	all, threads := map[string]found{}, map[string]*Thread{}
	for _, x := range s.Repos {
		for _, i := range x.Issues {
			if (i.Pull != nil && !s.may(bearer, "pull_requests", x)) || (i.Pull == nil && !s.may(bearer, "issues", x)) {
				continue
			}
			all[i.node()] = found{x, i}
			if i.Pull != nil {
				for _, t := range i.Pull.Threads {
					threads[t.ID] = t
				}
			}
		}
	}
	nodes := func(each func(found) any) (map[string]any, bool) {
		out := []any{}
		for _, n := range ids {
			if f, ok := all[n]; ok && !f.i.Deleted {
				out = append(out, each(f))
			} else {
				out = append(out, nil)
			}
		}
		return map[string]any{"nodes": out}, true
	}
	one := func(l map[string]any) (map[string]any, bool) {
		return map[string]any{"node": map[string]any{"list": l}}, true
	}
	switch {
	case strings.Contains(query, "isCrossRepository"):
		return nodes(func(f found) any {
			if f.i.Pull == nil {
				return map[string]any{}
			}
			return s.pull(f.x, f.i)
		})
	case strings.Contains(query, "issue: timelineItems"):
		return nodes(func(f found) any {
			if f.i.Pull != nil {
				return map[string]any{"pull": s.events(f.i, "")}
			}
			return map[string]any{"issue": s.events(f.i, "")}
		})
	case strings.Contains(query, "list: reviews"):
		return one(s.reviews(all[id].i.Pull, after))
	case strings.Contains(query, "list: reviewThreads"):
		return one(s.threads(all[id].i.Pull, after))
	case strings.Contains(query, "list: comments"):
		return one(s.comments(threads[id], after))
	case strings.Contains(query, "list: timelineItems"):
		return one(s.events(all[id].i, after))
	}
	return nil, false
}
