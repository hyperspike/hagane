package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/markup"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// The activity feed (docs/design/activity.md): an org's, a user's or a
// repo's events, newest first. hagane_activity (00082) picks a page of
// events the request may read; each item's subject is then read as it is
// now, under RLS, and an item whose subject is gone isn't listed.

// activityTypes are the event types a feed shows, by category (the
// types parameter). hagane_activity_type lists the same types, and
// TestActivityTypes checks it does.
var activityTypes = map[string][]string{
	"issues":   {"issue.opened", "issue.closed", "issue.reopened"},
	"pulls":    {"pull.opened", "pull.closed", "pull.reopened", "pull.merged", "pull.ready_for_review"},
	"comments": {"issue_comment.created"},
	"reviews":  {"pull_review.submitted"},
	"push":     {"push.created", "push.updated", "push.deleted"},
	"repos":    {"repo.created", "repo.forked", "repo.imported", "repo.renamed", "repo.transferred", "repo.visibility_changed", "repo.archived", "repo.unarchived"},
	"members":  {"member.added", "member.removed", "member.role_changed", "team_member.added", "team_member.removed"},
	"releases": {"release.published"},
}

// ExcerptLength is how much of a comment or review an item carries.
const excerptLength = 280

// activityFilter is a feed: one of orgs, repo or actor, and inOrg or
// inRepo to keep an actor's to one org or repo. orgs is nil unless the
// feed is of orgs.
type activityFilter struct {
	orgs                       []uuid.UUID
	repo, actor, inOrg, inRepo *uuid.UUID
	followed                   bool // the people the caller follows (00268)
}

func activityTypesParam(p api.ActivityTypesParam) ([]string, error) {
	cats := []string{}
	if p != "" {
		cats = strings.Split(p, ",")
	} else {
		for c := range activityTypes {
			cats = append(cats, c)
		}
	}
	var out []string
	for _, c := range cats {
		ts, ok := activityTypes[c]
		if !ok {
			return nil, problem(http.StatusBadRequest, "invalid_types",
				fmt.Sprintf("%q is not a category; use push, issues, pulls, reviews, comments, repos, members or releases.", c))
		}
		out = append(out, ts...)
	}
	return out, nil
}

// An activity cursor is the last item's (at, enterprise, seq).
func encodeActivityCursor(at time.Time, ent uuid.UUID, seq int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("%d|%s|%d", at.UnixMicro(), ent, seq)))
}

func decodeActivityCursor(c string) (time.Time, uuid.UUID, int64, error) {
	bad := problem(http.StatusBadRequest, "invalid_cursor", "The cursor is not one this API issued.")
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return time.Time{}, uuid.Nil, 0, bad
	}
	parts := strings.Split(string(b), "|")
	if len(parts) != 3 {
		return time.Time{}, uuid.Nil, 0, bad
	}
	us, err1 := strconv.ParseInt(parts[0], 10, 64)
	ent, err2 := uuid.Parse(parts[1])
	seq, err3 := strconv.ParseInt(parts[2], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return time.Time{}, uuid.Nil, 0, bad
	}
	return time.UnixMicro(us).UTC(), ent, seq, nil
}

// activityPayload is what an item reads from its event's payload: which
// issue, pull request, comment or review, a push's refs, and what a change
// to a repo or its people was (emitRepo, emitMember).
type activityPayload struct {
	Repo *struct {
		Name       string `json:"name"`
		Visibility string `json:"visibility"`
	} `json:"repo"`
	Source *struct {
		ID uuid.UUID `json:"id"`
	} `json:"source"`
	Member *struct {
		ID uuid.UUID `json:"id"`
	} `json:"member"`
	Team *struct {
		ID uuid.UUID `json:"id"`
	} `json:"team"`
	From string `json:"from"`
	Role string `json:"role"`

	Issue *struct {
		Number int64 `json:"number"`
	} `json:"issue"`
	Pull *struct {
		Number int64 `json:"number"`
	} `json:"pull"`
	Comment *struct {
		ID uuid.UUID `json:"id"`
	} `json:"comment"`
	Review *struct {
		ID uuid.UUID `json:"id"`
	} `json:"review"`
	Release *struct {
		ID uuid.UUID `json:"id"`
	} `json:"release"`
	Ref          string `json:"ref"`
	Before       string `json:"before"`
	After        string `json:"after"`
	Forced       bool   `json:"forced"`
	TotalCommits *int   `json:"total_commits"`
	Commits      []struct {
		ID      string `json:"id"`
		Message string `json:"message"`
	} `json:"commits"`
}

type issueKey struct {
	repo   uuid.UUID
	number int64
}

// activity reads a page of a feed.
func (s *Server) activity(ctx context.Context, f activityFilter, before api.ActivityBeforeParam, limit api.LimitParam,
	types api.ActivityTypesParam) (api.ActivityPage, error) {
	page := api.ActivityPage{Items: []api.ActivityItem{}}
	ts, err := activityTypesParam(types)
	if err != nil {
		return page, err
	}
	lim := limitOr(limit)
	params := db.ActivityParams{OrgIds: f.orgs, RepoID: f.repo, ActorID: f.actor, InOrg: f.inOrg, InRepo: f.inRepo, Types: ts, Lim: int32(lim)} // #nosec G115 -- lim is at most 100, the limit parameter's maximum
	if before != "" {
		at, ent, seq, err := decodeActivityCursor(before)
		if err != nil {
			return page, err
		}
		params.BeforeAt, params.BeforeEnt, params.BeforeSeq = &at, &ent, &seq
	}
	var rows []db.ActivityRow
	if f.followed {
		fs, err := q(ctx).FollowedActivity(ctx, db.FollowedActivityParams{Types: ts, BeforeAt: params.BeforeAt, BeforeEnt: params.BeforeEnt,
			BeforeSeq: params.BeforeSeq, Lim: int32(lim)}) // #nosec G115 -- lim is at most 100, the limit parameter's maximum
		if err != nil {
			return page, internalError(err)
		}
		for _, r := range fs {
			rows = append(rows, db.ActivityRow(r))
		}
	} else if rows, err = q(ctx).Activity(ctx, params); err != nil {
		return page, internalError(err)
	}
	var events []db.ActivityRow
	for _, r := range rows {
		if !r.Readable { // only a cursor: fewer than lim readable among the candidates
			page.NextBefore = encodeActivityCursor(r.At, r.EnterpriseID, r.Seq)
			continue
		}
		events = append(events, r)
	}
	if len(events) == lim {
		last := events[len(events)-1]
		page.NextBefore = encodeActivityCursor(last.At, last.EnterpriseID, last.Seq)
	}
	if len(events) == 0 {
		return page, nil
	}

	// What the page names, to read as it is now.
	payloads := make([]activityPayload, len(events))
	actors, repos, orgs := idSet{}, idSet{}, idSet{}
	var keyRepos []uuid.UUID
	var keyNumbers []int64
	var comments, reviews, sources, teams, releases []uuid.UUID
	for i, e := range events {
		if err := json.Unmarshal(e.Payload, &payloads[i]); err != nil {
			return page, internalError(err)
		}
		p := payloads[i]
		if e.ActorID != uuid.Nil {
			actors.add(&e.ActorID)
		}
		if p.Member != nil {
			actors.add(&p.Member.ID)
		}
		if p.Source != nil {
			sources = append(sources, p.Source.ID)
		}
		if p.Team != nil {
			teams = append(teams, p.Team.ID)
		}
		if e.RepoID != uuid.Nil {
			repos.add(&e.RepoID)
		}
		orgs.add(&e.OrgID)
		switch {
		case p.Pull != nil:
			keyRepos, keyNumbers = append(keyRepos, e.RepoID), append(keyNumbers, p.Pull.Number)
		case p.Issue != nil:
			keyRepos, keyNumbers = append(keyRepos, e.RepoID), append(keyNumbers, p.Issue.Number)
		}
		if p.Comment != nil {
			comments = append(comments, p.Comment.ID)
		}
		if p.Release != nil {
			releases = append(releases, p.Release.ID)
		}
		if p.Review != nil {
			reviews = append(reviews, p.Review.ID)
		}
	}
	qs := q(ctx)
	refs, err := refs(ctx, actors.list())
	if err != nil {
		return page, internalError(err)
	}
	repoRows, err := qs.ActivityRepos(ctx, repos.list())
	if err != nil {
		return page, internalError(err)
	}
	repoOf := map[uuid.UUID]api.ActivityRepository{}
	for _, r := range repoRows {
		repoOf[r.ID] = api.ActivityRepository{Id: r.ID, FullName: r.Owner + "/" + r.Name, Visibility: api.Visibility(r.Visibility)}
	}
	orgRows, err := qs.ActivityOrgs(ctx, orgs.list())
	if err != nil {
		return page, internalError(err)
	}
	orgOf := map[uuid.UUID]api.ActivityOrg{}
	for _, o := range orgRows {
		orgOf[o.ID] = api.ActivityOrg{Id: o.ID, Login: o.Login}
	}
	issueOf := map[issueKey]db.ActivityIssuesRow{}
	if len(keyRepos) > 0 {
		rows, err := qs.ActivityIssues(ctx, db.ActivityIssuesParams{RepoIds: keyRepos, Numbers: keyNumbers})
		if err != nil {
			return page, internalError(err)
		}
		for _, r := range rows {
			issueOf[issueKey{r.RepoID, r.Number}] = r // the pairs not asked for are never looked up
		}
	}
	commentOf := map[uuid.UUID]string{}
	if len(comments) > 0 {
		rows, err := qs.ActivityComments(ctx, comments)
		if err != nil {
			return page, internalError(err)
		}
		for _, r := range rows {
			commentOf[r.ID] = r.Body
		}
	}
	reviewOf := map[uuid.UUID]db.ActivityReviewsRow{}
	if len(reviews) > 0 {
		rows, err := qs.ActivityReviews(ctx, reviews)
		if err != nil {
			return page, internalError(err)
		}
		for _, r := range rows {
			reviewOf[r.ID] = r
		}
	}

	sourceOf := map[uuid.UUID]string{}
	if len(sources) > 0 {
		rows, err := qs.ActivityForkSources(ctx, sources)
		if err != nil {
			return page, internalError(err)
		}
		for _, r := range rows {
			sourceOf[r.ID] = r.Owner + "/" + r.Name
		}
	}
	teamOf := map[uuid.UUID]api.ActivityTeam{}
	if len(teams) > 0 {
		rows, err := qs.ActivityTeams(ctx, teams)
		if err != nil {
			return page, internalError(err)
		}
		for _, t := range rows {
			teamOf[t.ID] = api.ActivityTeam{Slug: t.Slug, Name: t.Name}
		}
	}

	releaseOf := map[uuid.UUID]api.ActivityRelease{}
	if len(releases) > 0 {
		rows, err := qs.ReleasesByID(ctx, releases)
		if err != nil {
			return page, internalError(err)
		}
		for _, r := range rows {
			releaseOf[r.ID] = api.ActivityRelease{Tag: r.Tag, Title: r.Title, Prerelease: r.Prerelease}
		}
	}

	for i, e := range events {
		repo, ok := repoOf[e.RepoID]
		if !ok && e.RepoID != uuid.Nil {
			continue
		}
		var subject api.ActivitySubject
		switch p := payloads[i]; {
		case p.Repo != nil:
			subject = api.ActivitySubject{Kind: api.ActivityKindRepo, Name: p.Repo.Name, From: p.From, Visibility: api.Visibility(p.Repo.Visibility)}
			if subject.Visibility == "" {
				subject.Visibility = repo.Visibility
			}
			if p.Source != nil {
				subject.From = sourceOf[p.Source.ID]
			}
		case p.Member != nil:
			subject = api.ActivitySubject{Kind: api.ActivityKindMember, Member: refOf(refs, &p.Member.ID), Role: p.Role, From: p.From}
			if p.Team != nil {
				subject.Team, ok = teamOf[p.Team.ID]
			} else {
				ok = true
			}
		case p.Release != nil:
			subject = api.ActivitySubject{Kind: api.ActivityKindRelease}
			subject.Release, ok = releaseOf[p.Release.ID]
		default:
			subject, ok = activitySubject(e.Type, p, e.RepoID, issueOf, commentOf, reviewOf)
		}
		if !ok {
			continue // its subject is gone, or isn't one this server knows
		}
		actor := api.PrincipalRef{Login: e.ActorLogin, Kind: api.PrincipalRefKind(e.ActorKind), OnBehalfOf: e.OnBehalfLogin}
		if r, ok := refs[e.ActorID]; ok && e.ActorID != uuid.Nil {
			actor = r
		}
		item := api.ActivityItem{Id: e.ID, At: e.At, Type: e.Type, Actor: actor, Repository: repo, Subject: subject}
		if o, ok := orgOf[e.OrgID]; ok {
			item.Org = o
		}
		page.Items = append(page.Items, item)
	}
	return page, nil
}

// activitySubject is an item's subject, from its event and what it names
// as that is now; ok is false when what it names is gone.
func activitySubject(typ string, p activityPayload, repo uuid.UUID, issues map[issueKey]db.ActivityIssuesRow,
	comments map[uuid.UUID]string, reviews map[uuid.UUID]db.ActivityReviewsRow) (api.ActivitySubject, bool) {
	parent := func(number int64) (api.ActivityParent, db.ActivityIssuesRow, bool) {
		i, ok := issues[issueKey{repo, number}]
		return api.ActivityParent{Number: i.Number, Title: i.Title, IsPull: i.Kind == "pull"}, i, ok
	}
	cat, _, _ := strings.Cut(typ, ".")
	switch cat {
	case "issue", "pull":
		var n int64
		switch {
		case cat == "pull" && p.Pull != nil:
			n = p.Pull.Number
		case cat == "issue" && p.Issue != nil:
			n = p.Issue.Number
		default:
			return api.ActivitySubject{}, false
		}
		_, i, ok := parent(n)
		if !ok {
			return api.ActivitySubject{}, false
		}
		s := api.ActivitySubject{Kind: api.ActivityKindIssue, Number: i.Number, Title: i.Title,
			State: api.IssueState(i.State), StateReason: i.StateReason}
		if i.Kind == "pull" {
			s.Kind, s.Draft, s.Merged, s.BaseRef, s.HeadRef = api.ActivityKindPull, i.Draft, i.Merged, i.BaseRef, i.HeadRef
		}
		return s, true
	case "issue_comment":
		if p.Issue == nil || p.Comment == nil {
			return api.ActivitySubject{}, false
		}
		on, _, ok := parent(p.Issue.Number)
		body, live := comments[p.Comment.ID]
		if !ok || !live {
			return api.ActivitySubject{}, false
		}
		return api.ActivitySubject{Kind: api.ActivityKindComment, Issue: on,
			Comment: api.ActivityComment{Id: p.Comment.ID, Excerpt: markup.Excerpt(body, excerptLength)}}, true
	case "pull_review":
		if p.Pull == nil || p.Review == nil {
			return api.ActivitySubject{}, false
		}
		on, _, ok := parent(p.Pull.Number)
		r, live := reviews[p.Review.ID]
		if !ok || !live {
			return api.ActivitySubject{}, false
		}
		return api.ActivitySubject{Kind: api.ActivityKindReview, Pull: on, Review: api.ActivityReview{Id: r.ID,
			State: api.ActivityReviewState(r.State), Excerpt: markup.Excerpt(r.Body, excerptLength)}}, true
	case "push":
		s := api.ActivitySubject{Kind: api.ActivityKindPush, Ref: p.Ref, Before: p.Before, After: p.After, Forced: p.Forced,
			RefKind: api.ActivitySubjectRefKindBranch}
		if strings.HasPrefix(p.Ref, "refs/tags/") {
			s.RefKind = api.ActivitySubjectRefKindTag
		}
		if p.TotalCommits != nil {
			s.TotalCommits = *p.TotalCommits
		}
		// The payload lists them oldest first, as GitHub's does; the feed
		// shows the newest few.
		for i := len(p.Commits) - 1; i >= 0 && len(s.Commits) < 3; i-- {
			c := p.Commits[i]
			msg, _, _ := strings.Cut(c.Message, "\n")
			s.Commits = append(s.Commits, api.ActivityCommit{Sha: c.ID, Message: msg})
		}
		return s, true
	}
	return api.ActivitySubject{}, false
}

func (s *Server) ListRepoActivity(ctx context.Context, req api.ListRepoActivityRequestObject) (api.ListRepoActivityResponseObject, error) {
	rid := uuid.MustParse(s.repoFrom(ctx).ID)
	page, err := s.activity(ctx, activityFilter{repo: &rid}, req.Params.Before, req.Params.Limit, req.Params.Types)
	if err != nil {
		return nil, err
	}
	return api.ListRepoActivity200JSONResponse(page), nil
}

func (s *Server) ListOrgActivity(ctx context.Context, req api.ListOrgActivityRequestObject) (api.ListOrgActivityResponseObject, error) {
	org, err := s.activityOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if org == nil {
		return nil, notFound()
	}
	f := activityFilter{orgs: []uuid.UUID{*org}}
	empty := api.ListOrgActivity200JSONResponse(api.ActivityPage{Items: []api.ActivityItem{}})
	if req.Params.Repo != "" {
		r, err := q(ctx).RepoByName(ctx, db.RepoByNameParams{Owner: req.Org, Name: req.Params.Repo})
		if store.NotFound(err) {
			return empty, nil
		}
		if err != nil {
			return nil, internalError(err)
		}
		f = activityFilter{repo: &r.ID}
	}
	if req.Params.Actor != "" {
		id, err := q(ctx).PrincipalByLogin(ctx, req.Params.Actor)
		if store.NotFound(err) {
			return empty, nil
		}
		if err != nil {
			return nil, internalError(err)
		}
		// By the actor's index, kept to the org (or the repo).
		f = activityFilter{actor: &id, inOrg: org, inRepo: f.repo}
	}
	page, err := s.activity(ctx, f, req.Params.Before, req.Params.Limit, req.Params.Types)
	if err != nil {
		return nil, err
	}
	return api.ListOrgActivity200JSONResponse(page), nil
}

// activityOrg is the org a feed is of, nil when the caller can't see it
// (a personal org is no org to the API, 00078).
func (s *Server) activityOrg(ctx context.Context, login string) (*uuid.UUID, error) {
	a, err := q(ctx).AuthorizeOrg(ctx, login)
	if store.NotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, internalError(err)
	}
	o, err := q(ctx).GetOrg(ctx, a.OrgID)
	if store.NotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, internalError(err)
	}
	if o.PersonalPrincipalID != nil {
		return nil, nil
	}
	return &o.ID, nil
}

func (s *Server) ListUserActivity(ctx context.Context, req api.ListUserActivityRequestObject) (api.ListUserActivityResponseObject, error) {
	if strings.HasPrefix(strings.ToLower(req.Login), "deleted-") { // as getUser
		return nil, notFound()
	}
	if _, err := q(ctx).GetProfile(ctx, req.Login); store.NotFound(err) {
		return nil, notFound()
	} else if err != nil {
		return nil, internalError(err)
	}
	id, err := q(ctx).PrincipalByLogin(ctx, req.Login)
	if err != nil {
		return nil, internalError(err)
	}
	f := activityFilter{actor: &id}
	if req.Params.Org != "" {
		org, err := s.activityOrg(ctx, req.Params.Org)
		if err != nil {
			return nil, err
		}
		if org == nil {
			return api.ListUserActivity200JSONResponse(api.ActivityPage{Items: []api.ActivityItem{}}), nil
		}
		f.inOrg = org
	}
	page, err := s.activity(ctx, f, req.Params.Before, req.Params.Limit, req.Params.Types)
	if err != nil {
		return nil, err
	}
	return api.ListUserActivity200JSONResponse(page), nil
}

// ListMyActivity is the caller's dashboard: the orgs they belong to, and
// their own repos'.
func (s *Server) ListMyActivity(ctx context.Context, req api.ListMyActivityRequestObject) (api.ListMyActivityResponseObject, error) {
	if req.Params.Following {
		if err := follower(ctx); err != nil {
			return nil, err
		}
		page, err := s.activity(ctx, activityFilter{followed: true}, req.Params.Before, req.Params.Limit, req.Params.Types)
		if err != nil {
			return nil, err
		}
		return api.ListMyActivity200JSONResponse(page), nil
	}
	orgs, err := q(ctx).MyActivityOrgs(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	if p := principalFrom(ctx); p != nil && p.Kind == "user" {
		own, err := q(ctx).PersonalOrgOf(ctx, p.Login)
		switch {
		case err == nil:
			orgs = append(orgs, own)
		case !store.NotFound(err):
			return nil, internalError(err)
		}
	}
	if len(orgs) == 0 {
		return api.ListMyActivity200JSONResponse(api.ActivityPage{Items: []api.ActivityItem{}}), nil
	}
	page, err := s.activity(ctx, activityFilter{orgs: orgs}, req.Params.Before, req.Params.Limit, req.Params.Types)
	if err != nil {
		return nil, err
	}
	return api.ListMyActivity200JSONResponse(page), nil
}
