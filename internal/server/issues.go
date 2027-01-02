package server

// Issues (00036). RLS lets a request read a repo's issues with
// repo.issues.read and write with at least the permission a change needs;
// who may change what past that (an author's own edits, a triager's, the
// lock) is decided here from the caller's effective permissions. Every
// change writes its timeline entry (issue_events), an audit record and an
// outbox event in the same transaction.

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/templates"
)

const maxAssignees = 10

// scope is the request's repo and what the caller may do on it.
type scope struct {
	repo  *repoRow
	rid   uuid.UUID
	perms []string
	p     *Principal
}

func (s *Server) issueScope(ctx context.Context) scope {
	r := s.repoFrom(ctx)
	return scope{repo: r, rid: uuid.MustParse(r.ID), perms: viewerPermissions(ctx), p: principalFrom(ctx)}
}

func (sc scope) has(perm string) bool { return slices.Contains(sc.perms, perm) }
func (sc scope) triage() bool         { return sc.has("repo.issues.triage") }

// confidentialRead reads every confidential issue of a repo (00104). Its
// author and assignees read one without it.
const confidentialRead = "repo.issues.confidential.read"

// issuePerm is what reads an issue's events.
func issuePerm(confidential bool) string {
	if confidential {
		return confidentialRead
	}
	return "repo.issues.read"
}

// ownConfidential says the caller's credential lets them see the
// confidential issues they wrote or are assigned, as
// hagane_own_confidential says: a narrowed one must name the permission.
func ownConfidential(ctx context.Context, sc scope) bool {
	c := credentialFrom(ctx)
	return sc.p != nil && (c == nil || ((c.Perms == nil || slices.Contains(c.Perms, confidentialRead)) &&
		(c.Repos == nil || slices.Contains(c.Repos, sc.repo.ID))))
}

// mine says the caller wrote it: they are its author, or the human an
// agent author acted for.
func (sc scope) mine(author, onBehalf *uuid.UUID) bool {
	if sc.p == nil {
		return false
	}
	id := uuid.MustParse(sc.p.ID)
	return (author != nil && *author == id) || (onBehalf != nil && *onBehalf == id)
}

func (sc scope) actor() (*uuid.UUID, *uuid.UUID) {
	if sc.p == nil {
		return nil, nil
	}
	return uuidPtr(sc.p.ID), uuidPtr(sc.p.OnBehalfOf)
}

// writable refuses a write nobody may make now: anonymous, or on an
// archived repo.
func (sc scope) writable() error {
	if sc.p == nil {
		return problem(http.StatusUnauthorized, "unauthenticated", "Sign in.")
	}
	if sc.repo.Archived {
		return problem(http.StatusConflict, "archived", "The repository is archived: it is read-only.")
	}
	return nil
}

func needTriage(what string) error {
	return problem(http.StatusForbidden, "forbidden", what+" needs repo.issues.triage.")
}

func issueLocked() error {
	return problem(http.StatusConflict, "locked", "The issue is locked: only those who can triage it may comment, react or edit.")
}

func (s *Server) getIssue(ctx context.Context, sc scope, number int64) (db.Issue, error) {
	i, err := q(ctx).GetIssue(ctx, db.GetIssueParams{RepoID: sc.rid, Number: number})
	if store.NotFound(err) {
		return i, problem(http.StatusNotFound, "not_found", "The repository has no issue "+strconv.FormatInt(number, 10)+".")
	}
	if err != nil {
		return i, internalError(err)
	}
	return i, nil
}

// --- bylines ---

var ghost = api.PrincipalRef{Login: "ghost", Kind: api.PrincipalRefKindUser}

// refs are the bylines of ids, principals' and import identities', a purged
// one's being ghost.
func refs(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]api.PrincipalRef, error) {
	out := map[uuid.UUID]api.PrincipalRef{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q(ctx).PrincipalRefs(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.ID] = api.PrincipalRef{Login: r.Login, Kind: api.PrincipalRefKind(r.Kind), DisplayName: r.DisplayName,
			OnBehalfOf: r.OnBehalfLogin, AvatarUrl: userAvatarURL(ctx, r.Login, r.AvatarHash)}
	}
	var rest []uuid.UUID
	for _, id := range ids {
		if _, ok := out[id]; !ok {
			rest = append(rest, id)
		}
	}
	if len(rest) == 0 {
		return out, nil
	}
	them, err := q(ctx).ImportIdentityRefs(ctx, rest)
	if err != nil {
		return nil, err
	}
	for _, r := range them {
		a := ghost
		a.Imported = api.ImportedAccount{Login: r.Login, Host: r.Host, Url: r.Url}
		out[r.ID] = a
	}
	return out, nil
}

func refOf(m map[uuid.UUID]api.PrincipalRef, id *uuid.UUID) api.PrincipalRef {
	if id == nil {
		return ghost
	}
	if r, ok := m[*id]; ok {
		return r
	}
	return ghost
}

// bylineOf is who wrote an imported row: a person here, once the account
// it came from is mapped to them, and that account either way.
func bylineOf(m map[uuid.UUID]api.PrincipalRef, id, imported *uuid.UUID) api.PrincipalRef {
	a := refOf(m, id)
	if imported != nil {
		a.Imported = refOf(m, imported).Imported
	}
	return a
}

type idSet map[uuid.UUID]bool

func (s idSet) add(ids ...*uuid.UUID) {
	for _, id := range ids {
		if id != nil {
			s[*id] = true
		}
	}
}

func (s idSet) list() []uuid.UUID {
	out := make([]uuid.UUID, 0, len(s))
	for id := range s {
		out = append(out, id)
	}
	return out
}

// --- conversions ---

func labelAPI(l db.Label) api.Label {
	return api.Label{Id: l.ID, Name: l.Name, Color: l.Color, Description: l.Description, Exclusive: l.Exclusive,
		Archived: l.ArchivedAt != nil, Org: l.OrgLabelID != nil}
}

func milestoneAPI(id uuid.UUID, title, desc string, due pgtype.Date, state string, closed *time.Time,
	created, updated time.Time, open, done int32) api.Milestone {
	m := api.Milestone{Id: id, Title: title, Description: desc, State: api.IssueState(state), OpenIssues: int(open),
		ClosedIssues: int(done), CreatedAt: created, UpdatedAt: updated}
	if due.Valid {
		m.DueOn.Time = due.Time
	}
	if closed != nil {
		m.ClosedAt = *closed
	}
	return m
}

func reactionsOf(rows []db.ReactionCountsRow, issue uuid.UUID, comment *uuid.UUID) api.Reactions {
	out := api.Reactions{Counts: map[string]int{}, Viewer: []api.ReactionContent{}}
	for _, r := range rows {
		if r.IssueID != issue || (comment == nil) != (r.CommentID == nil) || (comment != nil && *comment != *r.CommentID) {
			continue
		}
		out.Counts[r.Content] = int(r.N)
		if r.Mine {
			out.Viewer = append(out.Viewer, api.ReactionContent(r.Content))
		}
	}
	return out
}

// issuesAPI renders issues, with their labels, assignees, milestones,
// reactions and bylines, in a few queries for the lot.
func (s *Server) issuesAPI(ctx context.Context, sc scope, issues []db.Issue) ([]api.Issue, error) {
	out := make([]api.Issue, 0, len(issues))
	if len(issues) == 0 {
		return out, nil
	}
	ids := make([]uuid.UUID, len(issues))
	who, mids := idSet{}, idSet{}
	for i, is := range issues {
		ids[i] = is.ID
		who.add(is.AuthorID, is.ImportAuthorID, is.ClosedBy, is.ImportClosedBy)
		mids.add(is.MilestoneID)
	}
	lrows, err := q(ctx).IssueLabels(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	arows, err := q(ctx).IssueAssignees(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	for _, a := range arows {
		who.add(&a.PrincipalID)
	}
	theirs, err := q(ctx).ImportIssueAssignees(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	for _, a := range theirs {
		who.add(&a.IdentityID)
	}
	rrows, err := q(ctx).ReactionCounts(ctx, db.ReactionCountsParams{IssueIds: ids, CommentIds: []uuid.UUID{}})
	if err != nil {
		return nil, internalError(err)
	}
	ms := map[uuid.UUID]api.Milestone{}
	if len(mids) > 0 {
		mrows, err := q(ctx).MilestonesByID(ctx, db.MilestonesByIDParams{RepoID: sc.rid, Ids: mids.list()})
		if err != nil {
			return nil, internalError(err)
		}
		for _, m := range mrows {
			ms[m.ID] = milestoneAPI(m.ID, m.Title, m.Description, m.DueOn, m.State, m.ClosedAt, m.CreatedAt, m.UpdatedAt,
				m.OpenIssues, m.ClosedIssues)
		}
	}
	by, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	pl, err := planningOf(ctx, issues)
	if err != nil {
		return nil, err
	}
	canComment := sc.p != nil && !sc.repo.Archived && sc.has("repo.issues.create")
	own := ownConfidential(ctx, sc)
	for _, is := range issues {
		a := api.Issue{Id: is.ID, Number: is.Number, Title: is.Title, Body: is.Body, State: api.IssueState(is.State),
			Author: bylineOf(by, is.AuthorID, is.ImportAuthorID), Labels: []api.Label{}, Assignees: []api.PrincipalRef{}, Locked: is.LockedAt != nil,
			Confidential: is.Confidential, Comments: int(is.Comments), Reactions: reactionsOf(rrows, is.ID, nil), CreatedAt: is.CreatedAt, UpdatedAt: is.UpdatedAt,
			PullRequest: is.Kind == "pull"}
		if is.StateReason != nil {
			a.StateReason = api.StateReason(*is.StateReason)
		}
		if is.LockReason != nil {
			a.LockReason = api.LockReason(*is.LockReason)
		}
		if is.ClosedAt != nil {
			a.ClosedAt = *is.ClosedAt
			a.ClosedBy = bylineOf(by, is.ClosedBy, is.ImportClosedBy)
		}
		if is.MilestoneID != nil {
			a.Milestone = ms[*is.MilestoneID]
		}
		pl.render(&a, is)
		for _, l := range lrows {
			if l.IssueID == is.ID {
				a.Labels = append(a.Labels, labelAPI(db.Label{ID: l.ID, Name: l.Name, Color: l.Color, Description: l.Description,
					Exclusive: l.Exclusive, ArchivedAt: l.ArchivedAt}))
			}
		}
		for _, as := range theirs {
			if as.IssueID == is.ID {
				a.ImportedAssignees = append(a.ImportedAssignees, refOf(by, &as.IdentityID).Imported)
			}
		}
		assigned := false
		for _, as := range arows {
			if as.IssueID == is.ID {
				assigned = assigned || sc.mine(&as.PrincipalID, nil)
				a.Assignees = append(a.Assignees, refOf(by, &as.PrincipalID))
			}
		}
		mine, locked := sc.mine(is.AuthorID, is.OnBehalfOf), is.LockedAt != nil
		a.ViewerCan.Triage = canComment && sc.triage()
		a.ViewerCan.Edit = canComment && (sc.triage() || (mine && !locked))
		a.ViewerCan.Close = canComment && (sc.triage() || mine)
		a.ViewerCan.Comment = canComment && (sc.triage() || !locked)
		if is.Confidential {
			a.ViewerCan.SetConfidential = canComment && sc.triage() && sc.has(confidentialRead)
		} else { // and see it still
			a.ViewerCan.SetConfidential = canComment && is.Kind == "issue" && (sc.triage() || mine) &&
				(sc.has(confidentialRead) || (own && (mine || assigned)))
		}
		a.ViewerCan.Delete = sc.p != nil && sc.has("repo.issues.delete")
		out = append(out, a)
	}
	if err := relations(ctx, issues, out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Server) issueAPI(ctx context.Context, sc scope, i db.Issue) (api.Issue, error) {
	out, err := s.issuesAPI(ctx, sc, []db.Issue{i})
	if err != nil {
		return api.Issue{}, err
	}
	return out[0], nil
}

// timeline writes an issue_events entry.
func (s *Server) timeline(ctx context.Context, sc scope, issue uuid.UUID, kind string, data map[string]any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	actor, behalf := sc.actor()
	return q(ctx).InsertIssueEvent(ctx, db.InsertIssueEventParams{IssueID: issue, RepoID: sc.rid, Kind: kind,
		ActorID: actor, OnBehalfOf: behalf, Data: b, At: s.now()})
}

// issueEvent queues an outbox event about an issue: the issue as it is
// now, and what changed.
func issueEvent(ctx context.Context, typ string, is api.Issue, changes map[string]any) {
	issueEventFor(ctx, typ, issuePerm(is.Confidential), is, changes)
}

// issueEventFor is issueEvent, read with perm.
func issueEventFor(ctx context.Context, typ, perm string, is api.Issue, changes map[string]any) {
	p := map[string]any{"issue": is}
	if len(changes) > 0 {
		p["changes"] = changes
	}
	emit(ctx, typ, perm, p)
}

func issueAudited(ctx context.Context, i db.Issue, detail map[string]any) {
	st := stateFrom(ctx)
	st.resource = "issue:" + i.ID.String()
	if detail == nil {
		detail = map[string]any{}
	}
	detail["number"] = i.Number
	if i.Confidential {
		// The audit log's readers, and where it's streamed to, aren't the issue's.
		delete(detail, "title")
		detail["confidential"] = true
	}
	st.detail = detail
}

// --- labels by name ---

// labelScope is an exclusive label's scope: its name up to the last "/",
// if that is neither first nor last.
func labelScope(name string) string {
	i := strings.LastIndex(name, "/")
	if i <= 0 || i == len(name)-1 {
		return ""
	}
	return strings.ToLower(name[:i])
}

// labelsByName resolves names (case-insensitive) to the repo's labels:
// 400 naming the missing ones.
func labelsByName(ctx context.Context, sc scope, names []string) ([]db.Label, error) {
	want := make([]string, 0, len(names))
	for _, n := range names {
		if l := strings.ToLower(strings.TrimSpace(n)); l != "" && !slices.Contains(want, l) {
			want = append(want, l)
		}
	}
	if len(want) == 0 {
		return nil, nil
	}
	rows, err := q(ctx).LabelsByName(ctx, db.LabelsByNameParams{RepoID: sc.rid, Names: want})
	if err != nil {
		return nil, internalError(err)
	}
	if len(rows) != len(want) {
		var missing []string
		for _, w := range want {
			if !slices.ContainsFunc(rows, func(l db.Label) bool { return strings.ToLower(l.Name) == w }) {
				missing = append(missing, w)
			}
		}
		return nil, problem(http.StatusBadRequest, "unknown_label", "The repository has no label "+strings.Join(missing, ", ")+".")
	}
	return rows, nil
}

// oneOfEachScope refuses two exclusive labels of one scope.
func oneOfEachScope(ls []db.Label) error {
	seen := map[string]string{}
	for _, l := range ls {
		sc := labelScope(l.Name)
		if !l.Exclusive || sc == "" {
			continue
		}
		if other, ok := seen[sc]; ok {
			return problem(http.StatusBadRequest, "exclusive_scope", "Labels "+other+" and "+l.Name+" are both of the exclusive scope "+sc+".")
		}
		seen[sc] = l.Name
	}
	return nil
}

func (s *Server) currentLabels(ctx context.Context, issue uuid.UUID) ([]db.Label, error) {
	rows, err := q(ctx).IssueLabels(ctx, []uuid.UUID{issue})
	if err != nil {
		return nil, internalError(err)
	}
	out := make([]db.Label, len(rows))
	for i, r := range rows {
		out[i] = db.Label{ID: r.ID, RepoID: r.RepoID, Name: r.Name, Color: r.Color, Description: r.Description,
			Exclusive: r.Exclusive, ArchivedAt: r.ArchivedAt}
	}
	return out, nil
}

// labelChange is one label put on or taken off an issue.
type labelChange struct {
	label db.Label
	added bool
}

// applyLabels makes an issue's labels want: adds and removes, with their
// timeline entries.
func (s *Server) applyLabels(ctx context.Context, sc scope, issue uuid.UUID, have, want []db.Label) ([]labelChange, error) {
	var out []labelChange
	in := func(ls []db.Label, l db.Label) bool {
		return slices.ContainsFunc(ls, func(x db.Label) bool { return x.ID == l.ID })
	}
	for _, l := range have {
		if in(want, l) {
			continue
		}
		if _, err := q(ctx).RemoveIssueLabel(ctx, db.RemoveIssueLabelParams{IssueID: issue, LabelID: l.ID}); err != nil {
			return nil, internalError(err)
		}
		if err := s.timeline(ctx, sc, issue, "unlabeled", map[string]any{"label": map[string]any{"name": l.Name, "color": l.Color}}); err != nil {
			return nil, internalError(err)
		}
		out = append(out, labelChange{l, false})
	}
	for _, l := range want {
		if in(have, l) {
			continue
		}
		if _, err := q(ctx).AddIssueLabel(ctx, db.AddIssueLabelParams{IssueID: issue, LabelID: l.ID}); err != nil {
			return nil, internalError(err)
		}
		if err := s.timeline(ctx, sc, issue, "labeled", map[string]any{"label": map[string]any{"name": l.Name, "color": l.Color}}); err != nil {
			return nil, internalError(err)
		}
		out = append(out, labelChange{l, true})
	}
	return out, nil
}

func labelEvents(ctx context.Context, is api.Issue, changes []labelChange) {
	for _, c := range changes {
		typ := "issue.unlabeled"
		if c.added {
			typ = "issue.labeled"
		}
		issueEvent(ctx, typ, is, map[string]any{"label": labelAPI(c.label)})
	}
}

// assign assigns logins, refusing one who can't read the issue's kind (a
// pull request by repo.issues.read or repo.pulls.read), and more than
// maxAssignees in all.
func (s *Server) assign(ctx context.Context, sc scope, issue uuid.UUID, logins []string) ([]string, error) {
	cur, err := q(ctx).IssueAssignees(ctx, []uuid.UUID{issue})
	if err != nil {
		return nil, internalError(err)
	}
	n := len(cur)
	var added []string
	for _, login := range logins {
		v, err := q(ctx).IssueAssigneeOn(ctx, db.IssueAssigneeOnParams{IssueID: issue, Login: login})
		if err != nil {
			return nil, internalError(err)
		}
		id, perr := uuid.Parse(v)
		if perr != nil {
			return nil, problem(http.StatusBadRequest, "unassignable", login+" can't be assigned: they can't read this repository's issues.")
		}
		k, err := q(ctx).AddIssueAssignee(ctx, db.AddIssueAssigneeParams{IssueID: issue, PrincipalID: id})
		if err != nil {
			return nil, internalError(err)
		}
		if k == 0 {
			continue
		}
		if n++; n > maxAssignees {
			return nil, problem(http.StatusBadRequest, "too_many_assignees", "An issue has at most "+strconv.Itoa(maxAssignees)+" assignees.")
		}
		if err := s.timeline(ctx, sc, issue, "assigned", map[string]any{"assignee": login}); err != nil {
			return nil, internalError(err)
		}
		added = append(added, login)
	}
	return added, nil
}

func (s *Server) milestoneOf(ctx context.Context, sc scope, id uuid.UUID) (db.MilestonesByIDRow, error) {
	rows, err := q(ctx).MilestonesByID(ctx, db.MilestonesByIDParams{RepoID: sc.rid, Ids: []uuid.UUID{id}})
	if err != nil {
		return db.MilestonesByIDRow{}, internalError(err)
	}
	if len(rows) == 0 {
		return db.MilestonesByIDRow{}, problem(http.StatusBadRequest, "unknown_milestone", "The repository has no milestone "+id.String()+".")
	}
	return rows[0], nil
}

// --- issues ---

func (s *Server) ListIssues(ctx context.Context, req api.ListIssuesRequestObject) (api.ListIssuesResponseObject, error) {
	sc := s.issueScope(ctx)
	off, err := pageOf32(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	lim := limitOr(req.Params.Limit)
	pr := req.Params
	arg := db.ListIssuesParams{RepoID: sc.rid, State: string(pr.State), Labels: []string{}, Q: strings.TrimSpace(string(pr.Q)),
		Sort: string(pr.Sort), Dir: string(pr.Direction), Off: off, Lim: int32(lim + 1)} // #nosec G115 -- lim is at most 100, the limit parameter's maximum
	if arg.State == "" {
		arg.State = "open"
	}
	if arg.Dir == "" {
		arg.Dir = "desc"
	}
	if arg.Sort == "" {
		arg.Sort = "created"
		if arg.Q != "" {
			arg.Sort = "relevance"
		}
	}
	for _, l := range strings.Split(string(pr.Labels), ",") {
		if l = strings.ToLower(strings.TrimSpace(l)); l != "" {
			arg.Labels = append(arg.Labels, l)
		}
	}
	switch m := string(pr.Milestone); m {
	case "", "none", "any":
		arg.MilestoneMode = m
	default:
		id, err := uuid.Parse(m)
		if err != nil {
			return nil, problem(http.StatusBadRequest, "invalid_request", "milestone is a milestone id, none or any.")
		}
		arg.MilestoneMode, arg.MilestoneID = "id", &id
	}
	arg.Confidential = pr.Confidential
	none := uuid.Nil // a login nobody has matches nothing
	switch a := string(pr.Assignee); a {
	case "", "none", "any":
		arg.AssigneeMode = a
	default:
		arg.AssigneeMode, arg.AssigneeID = "id", &none
		if id, err := q(ctx).PrincipalByLogin(ctx, a); err == nil {
			arg.AssigneeID = &id
		} else if !store.NotFound(err) {
			return nil, internalError(err)
		}
	}
	if a := string(pr.Author); a != "" {
		arg.AuthorID = &none
		if id, err := q(ctx).PrincipalByLogin(ctx, a); err == nil {
			arg.AuthorID = &id
		} else if !store.NotFound(err) {
			return nil, internalError(err)
		}
	}
	if err := listPlanning(ctx, sc, pr, &arg); err != nil {
		return nil, err
	}
	rows, err := q(ctx).ListIssues(ctx, arg)
	if err != nil {
		return nil, internalError(err)
	}
	page := api.IssuePage{}
	if pr.Count {
		n, err := q(ctx).CountIssues(ctx, db.CountIssuesParams{RepoID: arg.RepoID, State: arg.State, Labels: arg.Labels, MilestoneMode: arg.MilestoneMode, MilestoneID: arg.MilestoneID,
			AssigneeMode: arg.AssigneeMode, AssigneeID: arg.AssigneeID, AuthorID: arg.AuthorID, Confidential: arg.Confidential, Q: arg.Q,
			TypeMode: arg.TypeMode, TypeID: arg.TypeID, Fields: arg.Fields})
		if err != nil {
			return nil, internalError(err)
		}
		total := int(n)
		page.TotalCount = &total
	}
	if len(rows) > lim {
		rows, page.NextCursor = rows[:lim], encodeCursor(strconv.Itoa(int(off)+lim))
	}
	if page.Items, err = s.issuesAPI(ctx, sc, rows); err != nil {
		return nil, err
	}
	return api.ListIssues200JSONResponse(page), nil
}

func (s *Server) GetIssue(ctx context.Context, req api.GetIssueRequestObject) (api.GetIssueResponseObject, error) {
	sc := s.issueScope(ctx)
	i, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, s.forwarded(ctx, sc, req.Number, err)
	}
	out, err := s.issueAPI(ctx, sc, i)
	if err != nil {
		return nil, err
	}
	if i.Kind == "issue" {
		if out.ClosingPulls, err = closingLinks(ctx, i.ID); err != nil {
			return nil, err
		}
	}
	return api.GetIssue200JSONResponse(out), nil
}

func (s *Server) CreateIssue(ctx context.Context, req api.CreateIssueRequestObject) (api.CreateIssueResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	b := req.Body
	var zero uuid.UUID
	if (len(b.Labels) > 0 || len(b.Assignees) > 0 || b.Milestone != zero || len(b.IssueFieldValues) > 0) && !sc.triage() {
		return nil, needTriage("Setting labels, assignees, a milestone or issue field values")
	}
	labels, err := labelsByName(ctx, sc, b.Labels)
	if err != nil {
		return nil, err
	}
	if err := oneOfEachScope(labels); err != nil {
		return nil, err
	}
	var mid *uuid.UUID
	var mtitle string
	if b.Milestone != zero {
		m, err := s.milestoneOf(ctx, sc, b.Milestone)
		if err != nil {
			return nil, err
		}
		mid, mtitle = &m.ID, m.Title
	}
	title := strings.TrimSpace(b.Title)
	if title == "" {
		return nil, problem(http.StatusBadRequest, "invalid_request", "The title is blank.")
	}
	actor, behalf := sc.actor()
	if b.Confidential {
		if err := s.keepsSight(ctx, sc, nil, actor, behalf); err != nil {
			return nil, err
		}
	}
	var tmpl templates.Issue
	if b.Template != "" {
		if tmpl, err = s.issueTemplate(ctx, sc, b.Template); err != nil {
			return nil, err
		}
	}
	// Anyone who opens it may give it a type, or the template may.
	var typ *db.IssueType
	if b.Type != "" {
		t, err := issueTypeNamed(ctx, sc, b.Type)
		if err != nil {
			return nil, err
		}
		typ = &t
	} else if typ, err = templateType(ctx, sc, tmpl.Type); err != nil {
		return nil, err
	}
	var tid *uuid.UUID
	if typ != nil {
		tid = &typ.ID
	}
	n, err := q(ctx).NextIssueNumber(ctx, db.NextIssueNumberParams{RepoID: sc.rid, Kind: "issue"})
	if err != nil {
		return nil, internalError(err)
	}
	i, err := q(ctx).CreateIssue(ctx, db.CreateIssueParams{RepoID: sc.rid, Number: n, Kind: "issue", Title: title, Body: b.Body,
		AuthorID: actor, OnBehalfOf: behalf, MilestoneID: mid, Confidential: b.Confidential, TypeID: tid, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if err := s.setRefs(ctx, i.ID, refPart{}, i.Body); err != nil {
		return nil, err
	}
	// The template's first: that needs an issue nothing has happened to.
	given, err := s.applyTemplate(ctx, sc, i, tmpl, labels)
	if err != nil {
		return nil, err
	}
	// The labels are in issue.opened's issue.
	if _, err := s.applyLabels(ctx, sc, i.ID, given, append(slices.Clone(given), labels...)); err != nil {
		return nil, err
	}
	if mid != nil {
		if err := s.timeline(ctx, sc, i.ID, "milestoned", map[string]any{"milestone": mtitle}); err != nil {
			return nil, internalError(err)
		}
	}
	if _, err := s.assign(ctx, sc, i.ID, b.Assignees); err != nil {
		return nil, err
	}
	if typ != nil {
		if err := s.timeline(ctx, sc, i.ID, "typed", map[string]any{"type": typeData(*typ)}); err != nil {
			return nil, internalError(err)
		}
	}
	if _, err := s.setFieldValues(ctx, sc, &i, b.IssueFieldValues); err != nil {
		return nil, err
	}
	out, err := s.issueAPI(ctx, sc, i)
	if err != nil {
		return nil, err
	}
	issueAudited(ctx, i, map[string]any{"title": i.Title})
	issueEvent(ctx, "issue.opened", out, nil)
	return api.CreateIssue201JSONResponse(out), nil
}

// keepsSight refuses to make an issue confidential for a caller who
// couldn't see it then: one of a narrowed token, or who triages by a role
// without the permission and has no part in it.
func (s *Server) keepsSight(ctx context.Context, sc scope, id, author, behalf *uuid.UUID) error {
	sees, err := q(ctx).SeesConfidential(ctx, db.SeesConfidentialParams{RepoID: sc.rid, ID: id, AuthorID: author, OnBehalfOf: behalf})
	if err != nil {
		return internalError(err)
	}
	if !sees {
		return problem(http.StatusForbidden, "forbidden", "You couldn't see the issue once it is confidential: that needs "+confidentialRead+
			", which a token must name (issues:confidential).")
	}
	return nil
}

// issueFields are an issue's changeable fields, to write back whole.
func issueFields(i db.Issue) db.UpdateIssueParams {
	return db.UpdateIssueParams{ID: i.ID, Title: i.Title, Body: i.Body, State: i.State, StateReason: i.StateReason,
		ClosedAt: i.ClosedAt, ClosedBy: i.ClosedBy, MilestoneID: i.MilestoneID, LockedAt: i.LockedAt, LockReason: i.LockReason,
		Confidential: i.Confidential}
}

func (s *Server) UpdateIssue(ctx context.Context, req api.UpdateIssueRequestObject) (api.UpdateIssueResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	i, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	b := req.Body
	mine, locked := sc.mine(i.AuthorID, i.OnBehalfOf), i.LockedAt != nil
	if b.Title != nil || b.Body != nil {
		switch {
		case sc.triage():
		case mine && locked:
			return nil, issueLocked()
		case !mine:
			return nil, needTriage("Editing someone else's issue")
		}
	}
	if b.State != nil && !sc.triage() && !mine {
		return nil, needTriage("Closing or reopening someone else's issue")
	}
	if (b.Milestone != nil || (b.ClearMilestone != nil && *b.ClearMilestone)) && !sc.triage() {
		return nil, needTriage("Setting the milestone")
	}
	retype := b.Type != nil || (b.ClearType != nil && *b.ClearType)
	if (retype || b.IssueFieldValues != nil) && !sc.triage() {
		return nil, needTriage("Setting the type or issue field values")
	}
	var typ *db.IssueType
	if b.Type != nil {
		t, err := issueTypeNamed(ctx, sc, *b.Type)
		if err != nil {
			return nil, err
		}
		typ = &t
	}
	was := i.Confidential
	hide := b.Confidential != nil && *b.Confidential && !was
	show := b.Confidential != nil && !*b.Confidential && was
	switch {
	case hide && i.Kind == "pull":
		return nil, problem(http.StatusBadRequest, "pull_request", "A pull request can't be confidential: its branches can be read by everyone who reads the repository.")
	case hide && !sc.triage() && !mine:
		return nil, needTriage("Making someone else's issue confidential")
	case hide:
		if err := s.keepsSight(ctx, sc, &i.ID, i.AuthorID, i.OnBehalfOf); err != nil {
			return nil, err
		}
	case show && (!sc.triage() || !sc.has(confidentialRead)):
		return nil, problem(http.StatusForbidden, "forbidden", "Making a confidential issue public needs repo.issues.triage and "+confidentialRead+".")
	}
	f := issueFields(i)
	f.At = s.now()
	changes := map[string]any{}
	var typs []string
	var tl []func() error
	if b.Title != nil {
		t := strings.TrimSpace(*b.Title)
		if t == "" {
			return nil, problem(http.StatusBadRequest, "invalid_request", "The title is blank.")
		}
		if t != i.Title {
			from := i.Title
			changes["title"] = map[string]any{"from": from}
			f.Title = t
			tl = append(tl, func() error { return s.timeline(ctx, sc, i.ID, "renamed", map[string]any{"from": from, "to": t}) })
		}
	}
	if b.Body != nil && *b.Body != i.Body {
		changes["body"] = map[string]any{"from": i.Body}
		f.Body = *b.Body
	}
	if len(changes) > 0 {
		typs = append(typs, "issue.edited")
	}
	if b.State != nil && string(*b.State) != i.State {
		actor, _ := sc.actor()
		now := s.now()
		if *b.State == api.Closed {
			reason := "completed"
			if b.StateReason != nil {
				reason = string(*b.StateReason)
			}
			f.State, f.StateReason, f.ClosedAt, f.ClosedBy = "closed", &reason, &now, actor
			typs = append(typs, "issue.closed")
			tl = append(tl, func() error { return s.timeline(ctx, sc, i.ID, "closed", map[string]any{"state_reason": reason}) })
		} else {
			if i.Kind == "pull" {
				return nil, problem(http.StatusConflict, "pull_request", "Reopen a pull request with updatePull.")
			}
			reason := "reopened"
			f.State, f.StateReason, f.ClosedAt, f.ClosedBy = "open", &reason, nil, nil
			typs = append(typs, "issue.reopened")
			tl = append(tl, func() error { return s.timeline(ctx, sc, i.ID, "reopened", map[string]any{}) })
		}
	}
	if b.ClearMilestone != nil && *b.ClearMilestone && i.MilestoneID != nil {
		old, err := s.milestoneOf(ctx, sc, *i.MilestoneID)
		if err != nil {
			return nil, err
		}
		f.MilestoneID = nil
		typs = append(typs, "issue.demilestoned")
		tl = append(tl, func() error { return s.timeline(ctx, sc, i.ID, "demilestoned", map[string]any{"milestone": old.Title}) })
	} else if b.Milestone != nil && (i.MilestoneID == nil || *i.MilestoneID != *b.Milestone) {
		m, err := s.milestoneOf(ctx, sc, *b.Milestone)
		if err != nil {
			return nil, err
		}
		f.MilestoneID = &m.ID
		typs = append(typs, "issue.milestoned")
		tl = append(tl, func() error { return s.timeline(ctx, sc, i.ID, "milestoned", map[string]any{"milestone": m.Title}) })
	}
	if hide || show {
		f.Confidential = hide
		kind := "made_public"
		if hide {
			kind = "made_confidential"
		}
		typs = append(typs, "issue."+kind)
		tl = append(tl, func() error { return s.timeline(ctx, sc, i.ID, kind, map[string]any{}) })
	}
	if len(typs) > 0 {
		if i, err = q(ctx).UpdateIssue(ctx, f); err != nil {
			return nil, internalError(err)
		}
		if hide {
			if err := q(ctx).HideIssueEvents(ctx, i.ID); err != nil {
				return nil, internalError(err)
			}
		}
		for _, t := range tl {
			if err := t(); err != nil {
				return nil, internalError(err)
			}
		}
		if changes["body"] != nil {
			if err := s.setRefs(ctx, i.ID, refPart{}, i.Body); err != nil {
				return nil, err
			}
		}
	}
	var pev []planEvent
	if retype {
		if pev, err = s.setIssueType(ctx, sc, &i, typ); err != nil {
			return nil, err
		}
	}
	if b.IssueFieldValues != nil {
		vev, err := s.setFieldValues(ctx, sc, &i, *b.IssueFieldValues)
		if err != nil {
			return nil, err
		}
		pev = append(pev, vev...)
	}
	out, err := s.issueAPI(ctx, sc, i)
	if err != nil {
		return nil, err
	}
	if slices.Contains(typs, "issue.closed") {
		if out.ParentReadyToClose, err = s.readyToClose(ctx, sc, i); err != nil {
			return nil, err
		}
	}
	issueAudited(ctx, i, map[string]any{"changed": append(typs, planTypes(pev)...)})
	planEvents(ctx, issuePerm(i.Confidential), out, pev)
	for _, t := range typs {
		var c map[string]any
		if t == "issue.edited" {
			c = changes
		}
		// What an issue made public was before stays confidential.
		perm := issuePerm(was || i.Confidential)
		if t == "issue.made_public" {
			perm = issuePerm(false)
		}
		issueEventFor(ctx, t, perm, out, c)
	}
	return api.UpdateIssue200JSONResponse(out), nil
}

func (s *Server) DeleteIssue(ctx context.Context, req api.DeleteIssueRequestObject) (api.DeleteIssueResponseObject, error) {
	sc := s.issueScope(ctx)
	if sc.p == nil {
		return nil, problem(http.StatusUnauthorized, "unauthenticated", "Sign in.")
	}
	i, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	actor, _ := sc.actor()
	// Its sub-issues and links go with it (hagane_issue_relations_deleted).
	if err := q(ctx).LockIssueRelations(ctx, db.LockIssueRelationsParams{A: sc.rid, B: sc.rid}); err != nil {
		return nil, internalError(err)
	}
	if _, err := q(ctx).DeleteIssue(ctx, db.DeleteIssueParams{ID: i.ID, At: s.now(), By: actor}); err != nil {
		return nil, internalError(err)
	}
	issueAudited(ctx, i, map[string]any{"title": i.Title})
	emit(ctx, "issue.deleted", issuePerm(i.Confidential), map[string]any{"issue": map[string]any{"id": i.ID, "number": i.Number}})
	return api.DeleteIssue204Response{}, nil
}

func (s *Server) setLock(ctx context.Context, sc scope, number int64, lock bool, reason api.LockReason) (api.Issue, error) {
	if err := sc.writable(); err != nil {
		return api.Issue{}, err
	}
	i, err := s.getIssue(ctx, sc, number)
	if err != nil {
		return api.Issue{}, err
	}
	f := issueFields(i)
	f.At = s.now()
	kind, data := "unlocked", map[string]any{}
	if lock {
		now := s.now()
		f.LockedAt, f.LockReason, kind = &now, nil, "locked"
		if reason != "" {
			r := string(reason)
			f.LockReason, data["reason"] = &r, r
		}
	} else {
		f.LockedAt, f.LockReason = nil, nil
	}
	changed := (i.LockedAt != nil) != lock || (lock && !equalPtr(i.LockReason, f.LockReason))
	if changed {
		if i, err = q(ctx).UpdateIssue(ctx, f); err != nil {
			return api.Issue{}, internalError(err)
		}
		if err := s.timeline(ctx, sc, i.ID, kind, data); err != nil {
			return api.Issue{}, internalError(err)
		}
	}
	out, err := s.issueAPI(ctx, sc, i)
	if err != nil {
		return api.Issue{}, err
	}
	issueAudited(ctx, i, data)
	if changed {
		issueEvent(ctx, "issue."+kind, out, nil)
	}
	return out, nil
}

func equalPtr(a, b *string) bool { return (a == nil && b == nil) || (a != nil && b != nil && *a == *b) }

func (s *Server) LockIssue(ctx context.Context, req api.LockIssueRequestObject) (api.LockIssueResponseObject, error) {
	out, err := s.setLock(ctx, s.issueScope(ctx), req.Number, true, req.Body.Reason)
	if err != nil {
		return nil, err
	}
	return api.LockIssue200JSONResponse(out), nil
}

func (s *Server) UnlockIssue(ctx context.Context, req api.UnlockIssueRequestObject) (api.UnlockIssueResponseObject, error) {
	out, err := s.setLock(ctx, s.issueScope(ctx), req.Number, false, "")
	if err != nil {
		return nil, err
	}
	return api.UnlockIssue200JSONResponse(out), nil
}

// --- labels and assignees on an issue ---

func (s *Server) relabel(ctx context.Context, number int64, want func(sc scope, have []db.Label) ([]db.Label, error)) (api.Issue, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return api.Issue{}, err
	}
	i, err := s.getIssue(ctx, sc, number)
	if err != nil {
		return api.Issue{}, err
	}
	have, err := s.currentLabels(ctx, i.ID)
	if err != nil {
		return api.Issue{}, err
	}
	next, err := want(sc, have)
	if err != nil {
		return api.Issue{}, err
	}
	changes, err := s.applyLabels(ctx, sc, i.ID, have, next)
	if err != nil {
		return api.Issue{}, err
	}
	if len(changes) > 0 {
		if err := q(ctx).TouchIssue(ctx, db.TouchIssueParams{ID: i.ID, At: s.now()}); err != nil {
			return api.Issue{}, internalError(err)
		}
		i.UpdatedAt = s.now()
	}
	out, err := s.issueAPI(ctx, sc, i)
	if err != nil {
		return api.Issue{}, err
	}
	names := make([]string, len(out.Labels))
	for k, l := range out.Labels {
		names[k] = l.Name
	}
	issueAudited(ctx, i, map[string]any{"labels": names})
	labelEvents(ctx, out, changes)
	return out, nil
}

func (s *Server) AddIssueLabels(ctx context.Context, req api.AddIssueLabelsRequestObject) (api.AddIssueLabelsResponseObject, error) {
	out, err := s.relabel(ctx, req.Number, func(sc scope, have []db.Label) ([]db.Label, error) {
		add, err := labelsByName(ctx, sc, req.Body.Labels)
		if err != nil {
			return nil, err
		}
		if err := oneOfEachScope(add); err != nil {
			return nil, err
		}
		// A new exclusive label replaces the issue's other one of its scope.
		var next []db.Label
		for _, h := range have {
			drop := slices.ContainsFunc(add, func(a db.Label) bool {
				return a.ID != h.ID && a.Exclusive && h.Exclusive && labelScope(a.Name) != "" && labelScope(a.Name) == labelScope(h.Name)
			})
			if !drop {
				next = append(next, h)
			}
		}
		for _, a := range add {
			if !slices.ContainsFunc(next, func(x db.Label) bool { return x.ID == a.ID }) {
				next = append(next, a)
			}
		}
		return next, nil
	})
	if err != nil {
		return nil, err
	}
	return api.AddIssueLabels200JSONResponse(out), nil
}

func (s *Server) SetIssueLabels(ctx context.Context, req api.SetIssueLabelsRequestObject) (api.SetIssueLabelsResponseObject, error) {
	out, err := s.relabel(ctx, req.Number, func(sc scope, _ []db.Label) ([]db.Label, error) {
		next, err := labelsByName(ctx, sc, req.Body.Labels)
		if err != nil {
			return nil, err
		}
		return next, oneOfEachScope(next)
	})
	if err != nil {
		return nil, err
	}
	return api.SetIssueLabels200JSONResponse(out), nil
}

func (s *Server) RemoveIssueLabel(ctx context.Context, req api.RemoveIssueLabelRequestObject) (api.RemoveIssueLabelResponseObject, error) {
	out, err := s.relabel(ctx, req.Number, func(_ scope, have []db.Label) ([]db.Label, error) {
		k := slices.IndexFunc(have, func(l db.Label) bool { return l.ID == req.LabelId })
		if k < 0 {
			return nil, problem(http.StatusNotFound, "not_found", "The issue doesn't have that label.")
		}
		return slices.Delete(slices.Clone(have), k, k+1), nil
	})
	if err != nil {
		return nil, err
	}
	return api.RemoveIssueLabel200JSONResponse(out), nil
}

func (s *Server) AddIssueAssignees(ctx context.Context, req api.AddIssueAssigneesRequestObject) (api.AddIssueAssigneesResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	i, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	added, err := s.assign(ctx, sc, i.ID, req.Body.Assignees)
	if err != nil {
		return nil, err
	}
	if len(added) > 0 {
		if err := q(ctx).TouchIssue(ctx, db.TouchIssueParams{ID: i.ID, At: s.now()}); err != nil {
			return nil, internalError(err)
		}
		i.UpdatedAt = s.now()
	}
	out, err := s.issueAPI(ctx, sc, i)
	if err != nil {
		return nil, err
	}
	issueAudited(ctx, i, map[string]any{"assigned": added})
	for _, a := range added {
		issueEvent(ctx, "issue.assigned", out, map[string]any{"assignee": a})
	}
	return api.AddIssueAssignees200JSONResponse(out), nil
}

func (s *Server) RemoveIssueAssignee(ctx context.Context, req api.RemoveIssueAssigneeRequestObject) (api.RemoveIssueAssigneeResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	i, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	notAssigned := problem(http.StatusNotFound, "not_found", req.Login+" isn't assigned to the issue.")
	pid, err := q(ctx).PrincipalByLogin(ctx, req.Login)
	if store.NotFound(err) {
		return nil, notAssigned
	}
	if err != nil {
		return nil, internalError(err)
	}
	cur, err := q(ctx).IssueAssignees(ctx, []uuid.UUID{i.ID})
	if err != nil {
		return nil, internalError(err)
	}
	if !slices.ContainsFunc(cur, func(a db.IssueAssignee) bool { return a.PrincipalID == pid }) {
		return nil, notAssigned
	}
	// The removal comes last: an assignee taking themselves off a
	// confidential issue may not see it after.
	if err := s.timeline(ctx, sc, i.ID, "unassigned", map[string]any{"assignee": req.Login}); err != nil {
		return nil, internalError(err)
	}
	if err := q(ctx).TouchIssue(ctx, db.TouchIssueParams{ID: i.ID, At: s.now()}); err != nil {
		return nil, internalError(err)
	}
	i.UpdatedAt = s.now()
	if _, err := q(ctx).RemoveIssueAssignee(ctx, db.RemoveIssueAssigneeParams{IssueID: i.ID, PrincipalID: pid}); err != nil {
		return nil, internalError(err)
	}
	out, err := s.issueAPI(ctx, sc, i)
	if err != nil {
		return nil, err
	}
	issueAudited(ctx, i, map[string]any{"unassigned": req.Login})
	issueEvent(ctx, "issue.unassigned", out, map[string]any{"assignee": req.Login})
	return api.RemoveIssueAssignee200JSONResponse(out), nil
}
