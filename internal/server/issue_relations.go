package server

// Sub-issues and links between issues (00140, docs/design/planning.md §1).
// A sub-issue, or a link, joins two issues of one owner, in one repo or
// two. Changing one takes repo.issues.triage on the repo of the issue being
// changed (the sub-issue, or the blocked one) and sight of the other. One to
// an issue the caller can't read is never shown or counted: RLS drops it.
// Every change writes a timeline entry on both issues, and an outbox event
// on each side whose readers may all read the other side.

import (
	"bytes"
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// relationKinds are the timeline kinds that name another issue (data
// issue_id). ListIssueTimeline shows each only while the caller reads it.
var relationKinds = []string{"parent_added", "parent_removed", "sub_issue_added", "sub_issue_removed", "blocked_by_added",
	"blocked_by_removed", "blocking_added", "blocking_removed", "related_added", "related_removed"}

// relatedAPI is a linked issue as a list shows it.
func relatedAPI(id uuid.UUID, owner, repo string, number int64, title, state string, reason *string, conf bool, closed *time.Time) api.RelatedIssue {
	r := api.RelatedIssue{Id: id, Repository: owner + "/" + repo, Number: number, Title: title, State: api.IssueState(state), Confidential: conf}
	if reason != nil {
		r.StateReason = api.StateReason(*reason)
	}
	if closed != nil {
		r.ClosedAt = *closed
	}
	return r
}

func relatedRow(r db.RelatedIssuesRow) api.RelatedIssue {
	return relatedAPI(r.ID, r.OwnerLogin, r.RepoName, r.Number, r.Title, r.State, r.StateReason, r.Confidential, r.ClosedAt)
}

// relatedByID reads issues by id, as the caller sees them: one they can't
// read is absent.
func relatedByID(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]api.RelatedIssue, error) {
	out := map[uuid.UUID]api.RelatedIssue{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q(ctx).RelatedIssues(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	for _, r := range rows {
		out[r.ID] = relatedRow(r)
	}
	return out, nil
}

// relations fills in what issuesAPI shows of each issue's relations: its
// parent, and its sub-issues' and dependencies' counts.
func relations(ctx context.Context, issues []db.Issue, out []api.Issue) error {
	ids := make([]uuid.UUID, len(issues))
	parents := idSet{}
	for i, is := range issues {
		ids[i] = is.ID
		parents.add(is.ParentID)
	}
	counts, err := q(ctx).IssueRelationCounts(ctx, ids)
	if err != nil {
		return internalError(err)
	}
	ps, err := relatedByID(ctx, parents.list())
	if err != nil {
		return err
	}
	for i, is := range issues {
		for _, c := range counts {
			if c.ID != is.ID {
				continue
			}
			s := api.SubIssuesSummary{Total: int(c.SubTotal), Completed: int(c.SubClosed)}
			if s.Total > 0 {
				s.PercentCompleted = s.Completed * 100 / s.Total
			}
			out[i].SubIssuesSummary = s
			out[i].IssueDependenciesSummary = api.IssueDependenciesSummary{BlockedBy: int(c.BlockedByOpen), TotalBlockedBy: int(c.BlockedBy),
				Blocking: int(c.BlockingOpen), TotalBlocking: int(c.Blocking)}
		}
		if is.ParentID != nil {
			out[i].Parent = ps[*is.ParentID]
		}
	}
	return nil
}

// scopeOf is the scope of repo rid for the request: sc itself, or another
// repo of its owner.
func (s *Server) scopeOf(ctx context.Context, sc scope, rid uuid.UUID) (scope, error) {
	if rid == sc.rid {
		return sc, nil
	}
	row, err := q(ctx).GetRepo(ctx, rid)
	if store.NotFound(err) {
		return scope{}, problem(http.StatusNotFound, "not_found", "No such issue that you can read.")
	}
	if err != nil {
		return scope{}, internalError(err)
	}
	perms, err := q(ctx).RequestRepoPerms(ctx, rid)
	if err != nil {
		return scope{}, internalError(err)
	}
	return scope{repo: fromGetRepo(row), rid: rid, perms: perms, p: sc.p}, nil
}

func (sc scope) fullName() string { return sc.repo.Owner + "/" + sc.repo.Name }

// otherIssue is the issue a request names, by id or by number in
// repository (sc's when empty), with its repo's scope: an issue, not a
// pull request, of sc's owner, that the caller reads.
func (s *Server) otherIssue(ctx context.Context, sc scope, id uuid.UUID, repository string, number int64) (db.Issue, scope, error) {
	missing := problem(http.StatusNotFound, "not_found", "No such issue that you can read.")
	var i db.Issue
	var err error
	switch {
	case id != uuid.Nil:
		i, err = q(ctx).IssueByID(ctx, id)
	case number > 0:
		rid := sc.rid
		if repository != "" && !strings.EqualFold(repository, sc.fullName()) {
			owner, name, ok := strings.Cut(repository, "/")
			if !ok || owner == "" || name == "" {
				return i, sc, problem(http.StatusBadRequest, "invalid_request", "repository is owner/name.")
			}
			row, err := q(ctx).RepoByName(ctx, db.RepoByNameParams{Owner: owner, Name: name})
			if store.NotFound(err) {
				return i, sc, missing
			}
			if err != nil {
				return i, sc, internalError(err)
			}
			rid = row.ID
		}
		i, err = q(ctx).GetIssue(ctx, db.GetIssueParams{RepoID: rid, Number: number})
	default:
		return i, sc, problem(http.StatusBadRequest, "invalid_request", "Name the issue: its id, or its number (and repository).")
	}
	if store.NotFound(err) {
		return i, sc, missing
	}
	if err != nil {
		return i, sc, internalError(err)
	}
	osc, err := s.scopeOf(ctx, sc, i.RepoID)
	if err != nil {
		return i, sc, err
	}
	if !osc.has("repo.issues.read") {
		return i, sc, missing
	}
	if i.Kind != "issue" {
		return i, sc, notPull()
	}
	if osc.repo.OrgID != sc.repo.OrgID {
		return i, sc, problem(http.StatusBadRequest, "other_owner", "Issues are linked only within one owner: "+osc.fullName()+" isn't "+sc.repo.Owner+"'s.")
	}
	return i, osc, nil
}

func notPull() error {
	return problem(http.StatusBadRequest, "pull_request", "A pull request is never a parent, a sub-issue or linked: link it to an issue with a closing keyword (fixes #12).")
}

// relationError is a trigger's refusal (00140) as a problem.
func relationError(err error) error {
	switch {
	case store.IsConstraint(err, "issues_parent_cycle"):
		return problem(http.StatusConflict, "cycle", "That would put the issue below itself.")
	case store.IsConstraint(err, "issues_parent_depth"):
		return problem(http.StatusConflict, "too_deep", "Sub-issues nest at most 8 deep.")
	case store.IsConstraint(err, "issues_parent_children"):
		return problem(http.StatusConflict, "too_many", "A parent has at most 100 sub-issues.")
	case store.IsConstraint(err, "issues_parent_owner"), store.IsConstraint(err, "issue_links_owner"):
		return problem(http.StatusBadRequest, "other_owner", "Issues are linked only within one owner.")
	case store.IsConstraint(err, "issues_parent_kind"):
		return notPull()
	case store.IsConstraint(err, "issue_links_cycle"):
		return problem(http.StatusConflict, "cycle", "That would make the issues block each other.")
	case store.IsConstraint(err, "issue_links_count"):
		return problem(http.StatusConflict, "too_many", "An issue has at most 50 links of a kind.")
	}
	return internalError(err)
}

// repoJSON is a repo as a link event names it: what the webhook formats
// need of another repo than the event's.
func repoJSON(r *repoRow) map[string]any {
	return map[string]any{"id": r.ID, "name": r.Name, "full_name": r.Owner + "/" + r.Name, "description": r.Description,
		"visibility": r.Visibility, "default_branch": r.DefaultBranch, "archived": r.Archived, "fork": r.ForkOf != nil,
		"created_at": r.Created, "updated_at": r.Updated, "owner": map[string]any{"login": r.Owner, "user": r.OwnerUser != nil}}
}

// linkEvent queues typ about is (in sc's repo), naming other (in osc's)
// as kind. Everyone who reads the event must be able to read other, so
// another repo's issue is named only when that repo is public and the issue
// isn't confidential; otherwise this side has no event. In one repo, the
// event takes the permission of the less visible of the two.
func linkEvent(ctx context.Context, sc scope, typ, action string, is api.Issue, kind string, osc scope, other api.Issue) {
	if osc.rid != sc.rid && (osc.repo.Visibility != "public" || other.Confidential) {
		return
	}
	emitIn(ctx, sc.repo, typ, issuePerm(is.Confidential || other.Confidential), map[string]any{"issue": is, "action": action,
		"linked": map[string]any{"kind": kind, "issue": other, "repository": repoJSON(osc.repo)}})
}

func issueRef(sc scope, number int64) string {
	return sc.fullName() + "#" + strconv.FormatInt(number, 10)
}

// --- sub-issues ---

func (s *Server) ListSubIssues(ctx context.Context, req api.ListSubIssuesRequestObject) (api.ListSubIssuesResponseObject, error) {
	sc := s.issueScope(ctx)
	i, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).SubIssues(ctx, &i.ID)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.RelatedIssueList{Items: []api.RelatedIssue{}}
	for _, r := range rows {
		out.Items = append(out.Items, relatedAPI(r.ID, r.OwnerLogin, r.RepoName, r.Number, r.Title, r.State, r.StateReason, r.Confidential, r.ClosedAt))
	}
	return api.ListSubIssues200JSONResponse(out), nil
}

func (s *Server) GetIssueParent(ctx context.Context, req api.GetIssueParentRequestObject) (api.GetIssueParentResponseObject, error) {
	sc := s.issueScope(ctx)
	i, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	none := problem(http.StatusNotFound, "not_found", "The issue has no parent.")
	if i.ParentID == nil {
		return nil, none
	}
	ps, err := relatedByID(ctx, []uuid.UUID{*i.ParentID})
	if err != nil {
		return nil, err
	}
	p, ok := ps[*i.ParentID]
	if !ok {
		return nil, none // or one the caller can't read, which is the same
	}
	return api.GetIssueParent200JSONResponse(p), nil
}

// parentChange is a sub-issue's parent changing: the parent added or
// taken away, on both their timelines and in both sides' events.
func (s *Server) parentChange(ctx context.Context, added bool, csc scope, child db.Issue, psc scope, parent db.Issue) error {
	kind, sub, action := "parent_removed", "sub_issue_removed", "removed"
	if added {
		kind, sub, action = "parent_added", "sub_issue_added", "added"
	}
	if err := s.timeline(ctx, csc, child.ID, kind, map[string]any{"issue_id": parent.ID}); err != nil {
		return internalError(err)
	}
	if err := s.timeline(ctx, psc, parent.ID, sub, map[string]any{"issue_id": child.ID}); err != nil {
		return internalError(err)
	}
	ca, err := s.issueAPI(ctx, csc, child)
	if err != nil {
		return err
	}
	pa, err := s.issueAPI(ctx, psc, parent)
	if err != nil {
		return err
	}
	linkEvent(ctx, csc, "issue.parent_changed", action, ca, "parent", psc, pa)
	linkEvent(ctx, psc, "issue.sub_issues_changed", action, pa, "sub_issue", csc, ca)
	return nil
}

// subIssue is the sub-issue a request names, with its repo's scope, once
// the caller may change it: they triage its repo, which isn't archived.
func (s *Server) subIssue(ctx context.Context, sc scope, id uuid.UUID, repository string, number int64) (db.Issue, scope, error) {
	child, csc, err := s.otherIssue(ctx, sc, id, repository, number)
	if err != nil {
		return child, csc, err
	}
	if err := csc.writable(); err != nil {
		return child, csc, err
	}
	if !csc.triage() {
		return child, csc, problem(http.StatusForbidden, "forbidden", "Changing "+issueRef(csc, child.Number)+"'s parent needs repo.issues.triage on "+csc.fullName()+".")
	}
	return child, csc, nil
}

func (s *Server) AddSubIssue(ctx context.Context, req api.AddSubIssueRequestObject) (api.AddSubIssueResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	parent, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	if parent.Kind != "issue" {
		return nil, notPull()
	}
	b := req.Body
	child, csc, err := s.subIssue(ctx, sc, b.SubIssueId, b.Repository, b.Number)
	if err != nil {
		return nil, err
	}
	if child.ID == parent.ID {
		return nil, problem(http.StatusBadRequest, "invalid_request", "An issue can't be its own sub-issue.")
	}
	if child, err = lockRelations(ctx, sc.rid, child); err != nil {
		return nil, err
	}
	var old *db.Issue
	var osc scope
	switch {
	case child.ParentID != nil && *child.ParentID == parent.ID:
		out, err := s.issueAPI(ctx, sc, parent)
		if err != nil {
			return nil, err
		}
		issueAudited(ctx, parent, map[string]any{"sub_issue": issueRef(csc, child.Number), "added": false})
		return api.AddSubIssue201JSONResponse(out), nil
	case child.ParentID != nil && !b.ReplaceParent:
		return nil, problem(http.StatusConflict, "has_parent", "It has a parent issue already: send replace_parent to move it here.")
	case child.ParentID != nil:
		o, err := q(ctx).IssueByID(ctx, *child.ParentID)
		if store.NotFound(err) {
			return nil, problem(http.StatusConflict, "has_parent", "It has a parent issue already, which you can't change.")
		}
		if err != nil {
			return nil, internalError(err)
		}
		if osc, err = s.scopeOf(ctx, sc, o.RepoID); err != nil {
			return nil, err
		}
		old = &o
	}
	now := s.now()
	if child, err = q(ctx).SetIssueParent(ctx, db.SetIssueParentParams{ID: child.ID, ParentID: &parent.ID, At: now}); err != nil {
		return nil, relationError(err)
	}
	if err := q(ctx).TouchIssue(ctx, db.TouchIssueParams{ID: parent.ID, At: now}); err != nil {
		return nil, internalError(err)
	}
	parent.UpdatedAt = now
	if old != nil {
		if err := s.parentChange(ctx, false, csc, child, osc, *old); err != nil {
			return nil, err
		}
	}
	if err := s.parentChange(ctx, true, csc, child, sc, parent); err != nil {
		return nil, err
	}
	out, err := s.issueAPI(ctx, sc, parent)
	if err != nil {
		return nil, err
	}
	issueAudited(ctx, parent, map[string]any{"sub_issue": issueRef(csc, child.Number), "added": true})
	return api.AddSubIssue201JSONResponse(out), nil
}

func (s *Server) RemoveSubIssue(ctx context.Context, req api.RemoveSubIssueRequestObject) (api.RemoveSubIssueResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	parent, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	b := req.Body
	child, csc, err := s.subIssue(ctx, sc, b.SubIssueId, b.Repository, b.Number)
	if err != nil {
		return nil, err
	}
	if child, err = lockRelations(ctx, sc.rid, child); err != nil {
		return nil, err
	}
	if child.ParentID == nil || *child.ParentID != parent.ID {
		return nil, problem(http.StatusNotFound, "not_found", issueRef(csc, child.Number)+" isn't a sub-issue of this one.")
	}
	now := s.now()
	if child, err = q(ctx).SetIssueParent(ctx, db.SetIssueParentParams{ID: child.ID, At: now}); err != nil {
		return nil, relationError(err)
	}
	if err := q(ctx).TouchIssue(ctx, db.TouchIssueParams{ID: parent.ID, At: now}); err != nil {
		return nil, internalError(err)
	}
	parent.UpdatedAt = now
	if err := s.parentChange(ctx, false, csc, child, sc, parent); err != nil {
		return nil, err
	}
	out, err := s.issueAPI(ctx, sc, parent)
	if err != nil {
		return nil, err
	}
	issueAudited(ctx, parent, map[string]any{"sub_issue": issueRef(csc, child.Number), "removed": true})
	return api.RemoveSubIssue200JSONResponse(out), nil
}

func (s *Server) ReprioritizeSubIssue(ctx context.Context, req api.ReprioritizeSubIssueRequestObject) (api.ReprioritizeSubIssueResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	parent, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	b := req.Body
	if (b.AfterId == uuid.Nil) == (b.BeforeId == uuid.Nil) {
		return nil, problem(http.StatusBadRequest, "invalid_request", "Give after_id or before_id: one of them.")
	}
	child, csc, err := s.otherIssue(ctx, sc, b.SubIssueId, b.Repository, b.Number)
	if err != nil {
		return nil, err
	}
	if child, err = lockRelations(ctx, sc.rid, child); err != nil {
		return nil, err
	}
	if child.ParentID == nil || *child.ParentID != parent.ID {
		return nil, problem(http.StatusNotFound, "not_found", issueRef(csc, child.Number)+" isn't a sub-issue of this one.")
	}
	rows, err := q(ctx).SubIssues(ctx, &parent.ID)
	if err != nil {
		return nil, internalError(err)
	}
	// The order the caller sees, without the one moving, then with it.
	rows = slices.DeleteFunc(rows, func(r db.SubIssuesRow) bool { return r.ID == child.ID })
	anchor := b.AfterId
	if anchor == uuid.Nil {
		anchor = b.BeforeId
	}
	at := slices.IndexFunc(rows, func(r db.SubIssuesRow) bool { return r.ID == anchor })
	if at < 0 {
		return nil, problem(http.StatusBadRequest, "invalid_request", "after_id or before_id must be another sub-issue of this one.")
	}
	if b.AfterId != uuid.Nil {
		at++
	}
	rank := func(r db.SubIssuesRow) float64 {
		if r.SubIssueRank == nil {
			return 0
		}
		return *r.SubIssueRank
	}
	var next float64
	switch {
	case len(rows) == 0:
		next = 1
	case at == 0:
		next = rank(rows[0]) - 1
	case at == len(rows):
		next = rank(rows[at-1]) + 1
	default:
		next = (rank(rows[at-1]) + rank(rows[at])) / 2
	}
	move := func(id uuid.UUID, r float64) error {
		if _, err := q(ctx).RankSubIssue(ctx, db.RankSubIssueParams{ParentID: parent.ID, ChildID: id, Rank: r}); err != nil {
			return internalError(err)
		}
		return nil
	}
	if at > 0 && at < len(rows) && (next <= rank(rows[at-1]) || next >= rank(rows[at])) {
		// No room between them left: number the ones the caller sees again.
		order := slices.Insert(slices.Clone(rows), at, db.SubIssuesRow{ID: child.ID})
		for k, r := range order {
			if err := move(r.ID, float64(k+1)); err != nil {
				return nil, err
			}
		}
	} else if err := move(child.ID, next); err != nil {
		return nil, err
	}
	out, err := s.issueAPI(ctx, sc, parent)
	if err != nil {
		return nil, err
	}
	issueAudited(ctx, parent, map[string]any{"sub_issue": issueRef(csc, child.Number), "moved": true})
	return api.ReprioritizeSubIssue200JSONResponse(out), nil
}

// --- blocks and relates_to ---

// linkKind is a link as the issue at the path has it.
type linkKind struct {
	kind            string // issue_links.kind
	outward, inward bool   // the path's issue is its source, its target
}

var (
	linkBlockedBy = linkKind{kind: "blocks", inward: true}
	linkBlocking  = linkKind{kind: "blocks", outward: true}
	linkRelated   = linkKind{kind: "relates_to", outward: true, inward: true}
)

func (s *Server) listLinks(ctx context.Context, number int64, k linkKind) (api.RelatedIssueList, error) {
	sc := s.issueScope(ctx)
	out := api.RelatedIssueList{Items: []api.RelatedIssue{}}
	i, err := s.getIssue(ctx, sc, number)
	if err != nil {
		return out, err
	}
	rows, err := q(ctx).IssueLinksOf(ctx, db.IssueLinksOfParams{ID: i.ID, Kind: k.kind, Outward: k.outward, Inward: k.inward})
	if err != nil {
		return out, internalError(err)
	}
	for _, r := range rows {
		out.Items = append(out.Items, relatedAPI(r.ID, r.OwnerLogin, r.RepoName, r.Number, r.Title, r.State, r.StateReason, r.Confidential, r.ClosedAt))
	}
	return out, nil
}

func (s *Server) ListIssueBlockedBy(ctx context.Context, req api.ListIssueBlockedByRequestObject) (api.ListIssueBlockedByResponseObject, error) {
	out, err := s.listLinks(ctx, req.Number, linkBlockedBy)
	if err != nil {
		return nil, err
	}
	return api.ListIssueBlockedBy200JSONResponse(out), nil
}

func (s *Server) ListIssueBlocking(ctx context.Context, req api.ListIssueBlockingRequestObject) (api.ListIssueBlockingResponseObject, error) {
	out, err := s.listLinks(ctx, req.Number, linkBlocking)
	if err != nil {
		return nil, err
	}
	return api.ListIssueBlocking200JSONResponse(out), nil
}

func (s *Server) ListRelatedIssues(ctx context.Context, req api.ListRelatedIssuesRequestObject) (api.ListRelatedIssuesResponseObject, error) {
	out, err := s.listLinks(ctx, req.Number, linkRelated)
	if err != nil {
		return nil, err
	}
	return api.ListRelatedIssues200JSONResponse(out), nil
}

// link adds or takes away a link of the path's issue (k as it has it) to
// other, and gives the path's issue as it is after. The path's repo is
// triaged (x-permission); the other issue is read.
func (s *Server) link(ctx context.Context, number int64, k linkKind, add bool, other func(sc scope) (db.Issue, scope, error)) (api.Issue, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return api.Issue{}, err
	}
	i, err := s.getIssue(ctx, sc, number)
	if err != nil {
		return api.Issue{}, err
	}
	if i.Kind != "issue" {
		return api.Issue{}, notPull()
	}
	o, osc, err := other(sc)
	if err != nil {
		return api.Issue{}, err
	}
	if o.ID == i.ID {
		return api.Issue{}, problem(http.StatusBadRequest, "invalid_request", "An issue isn't linked to itself.")
	}
	if o, err = lockRelations(ctx, sc.rid, o); err != nil {
		return api.Issue{}, err
	}
	// Each pair is one row: the blocker first, or the smaller id.
	src, tgt := o.ID, i.ID
	if k == linkRelated && bytes.Compare(i.ID[:], o.ID[:]) < 0 {
		src, tgt = i.ID, o.ID
	}
	var n int64
	if add {
		n, err = q(ctx).AddIssueLink(ctx, db.AddIssueLinkParams{SourceID: src, TargetID: tgt, Kind: k.kind, At: s.now()})
		if err != nil {
			return api.Issue{}, relationError(err)
		}
	} else {
		if n, err = q(ctx).RemoveIssueLink(ctx, db.RemoveIssueLinkParams{SourceID: src, TargetID: tgt, Kind: k.kind}); err != nil {
			return api.Issue{}, internalError(err)
		}
		if n == 0 {
			return api.Issue{}, problem(http.StatusNotFound, "not_found", "The issues aren't linked so.")
		}
	}
	verb, action := "removed", "removed"
	if add {
		verb, action = "added", "added"
	}
	mine, theirs, typ := "blocked_by", "blocking", "issue.links_changed"
	if k == linkRelated {
		mine, theirs, typ = "related", "related", "issue.related_changed"
	}
	if n > 0 {
		if err := q(ctx).TouchIssue(ctx, db.TouchIssueParams{ID: i.ID, At: s.now()}); err != nil {
			return api.Issue{}, internalError(err)
		}
		i.UpdatedAt = s.now()
		if err := s.timeline(ctx, sc, i.ID, mine+"_"+verb, map[string]any{"issue_id": o.ID}); err != nil {
			return api.Issue{}, internalError(err)
		}
		if err := s.timeline(ctx, osc, o.ID, theirs+"_"+verb, map[string]any{"issue_id": i.ID}); err != nil {
			return api.Issue{}, internalError(err)
		}
	}
	out, err := s.issueAPI(ctx, sc, i)
	if err != nil {
		return api.Issue{}, err
	}
	if n > 0 {
		oa, err := s.issueAPI(ctx, osc, o)
		if err != nil {
			return api.Issue{}, err
		}
		linkEvent(ctx, sc, typ, action, out, mine, osc, oa)
		linkEvent(ctx, osc, typ, action, oa, theirs, sc, out)
	}
	issueAudited(ctx, i, map[string]any{mine: issueRef(osc, o.Number), verb: n > 0})
	return out, nil
}

// linked is the other issue of a link being taken away: one the caller
// reads, by id.
func (s *Server) linked(ctx context.Context, id uuid.UUID) func(sc scope) (db.Issue, scope, error) {
	return func(sc scope) (db.Issue, scope, error) {
		o, err := q(ctx).IssueByID(ctx, id)
		if store.NotFound(err) {
			return o, sc, problem(http.StatusNotFound, "not_found", "No such issue that you can read.")
		}
		if err != nil {
			return o, sc, internalError(err)
		}
		osc, err := s.scopeOf(ctx, sc, o.RepoID)
		return o, osc, err
	}
}

func (s *Server) named(ctx context.Context, b *api.LinkIssue) func(sc scope) (db.Issue, scope, error) {
	return func(sc scope) (db.Issue, scope, error) {
		return s.otherIssue(ctx, sc, b.IssueId, b.Repository, b.Number)
	}
}

func (s *Server) AddIssueBlockedBy(ctx context.Context, req api.AddIssueBlockedByRequestObject) (api.AddIssueBlockedByResponseObject, error) {
	out, err := s.link(ctx, req.Number, linkBlockedBy, true, s.named(ctx, req.Body))
	if err != nil {
		return nil, err
	}
	return api.AddIssueBlockedBy201JSONResponse(out), nil
}

func (s *Server) RemoveIssueBlockedBy(ctx context.Context, req api.RemoveIssueBlockedByRequestObject) (api.RemoveIssueBlockedByResponseObject, error) {
	out, err := s.link(ctx, req.Number, linkBlockedBy, false, s.linked(ctx, req.IssueId))
	if err != nil {
		return nil, err
	}
	return api.RemoveIssueBlockedBy200JSONResponse(out), nil
}

func (s *Server) AddRelatedIssue(ctx context.Context, req api.AddRelatedIssueRequestObject) (api.AddRelatedIssueResponseObject, error) {
	out, err := s.link(ctx, req.Number, linkRelated, true, s.named(ctx, req.Body))
	if err != nil {
		return nil, err
	}
	return api.AddRelatedIssue201JSONResponse(out), nil
}

func (s *Server) RemoveRelatedIssue(ctx context.Context, req api.RemoveRelatedIssueRequestObject) (api.RemoveRelatedIssueResponseObject, error) {
	out, err := s.link(ctx, req.Number, linkRelated, false, s.linked(ctx, req.IssueId))
	if err != nil {
		return nil, err
	}
	return api.RemoveRelatedIssue200JSONResponse(out), nil
}

// --- offer to close ---

// readyToClose is what closing child offers: its parent, when the caller
// reads it, it is open, and every sub-issue of it the caller reads is
// closed. The parent's participants are told too
// (issue.sub_issues_completed).
func (s *Server) readyToClose(ctx context.Context, sc scope, child db.Issue) (api.IssueRef, error) {
	if child.ParentID == nil {
		return api.IssueRef{}, nil
	}
	p, err := q(ctx).IssueByID(ctx, *child.ParentID)
	if store.NotFound(err) {
		return api.IssueRef{}, nil
	}
	if err != nil {
		return api.IssueRef{}, internalError(err)
	}
	if p.State != "open" {
		return api.IssueRef{}, nil
	}
	// All of them, not only those the closer reads: everyone who reads the
	// parent hears of it.
	all, err := q(ctx).SubIssuesClosed(ctx, p.ID)
	if err != nil {
		return api.IssueRef{}, internalError(err)
	}
	if !all {
		return api.IssueRef{}, nil
	}
	psc, err := s.scopeOf(ctx, sc, p.RepoID)
	if err != nil {
		return api.IssueRef{}, err
	}
	pa, err := s.issueAPI(ctx, psc, p)
	if err != nil {
		return api.IssueRef{}, err
	}
	emitIn(ctx, psc.repo, "issue.sub_issues_completed", issuePerm(p.Confidential), map[string]any{"issue": pa})
	return api.IssueRef{Owner: psc.repo.Owner, Repo: psc.repo.Name, Number: p.Number}, nil
}

// lockRelations takes the locks a change to sub-issues or links needs
// (hagane_lock_issue_relations), before any issue's row lock, and reads
// other again under them, as it may have changed meanwhile.
func lockRelations(ctx context.Context, rid uuid.UUID, other db.Issue) (db.Issue, error) {
	if err := q(ctx).LockIssueRelations(ctx, db.LockIssueRelationsParams{A: rid, B: other.RepoID}); err != nil {
		return other, internalError(err)
	}
	again, err := q(ctx).IssueByID(ctx, other.ID)
	if store.NotFound(err) {
		return other, notFound()
	}
	if err != nil {
		return other, internalError(err)
	}
	return again, nil
}
