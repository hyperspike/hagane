package server

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// A project's items. Every read is under the policies: an item whose issue
// the reader can't read isn't there for them, listed, counted, matched or
// moved after.

func itemValueAPI(f db.ProjectField, v db.ProjectItemValue) api.ProjectItemValue {
	out := api.ProjectItemValue{FieldId: f.ID, Name: f.Name, DataType: api.ProjectFieldKind(f.Kind)}
	switch {
	case v.TextValue != nil:
		out.Value = *v.TextValue
	case v.NumberValue != nil:
		out.Value = *v.NumberValue
	case v.DateValue.Valid:
		out.Value = v.DateValue.Time.Format(time.DateOnly)
	case v.OptionID != nil:
		for _, o := range projectOptions(f) {
			if o.ID == *v.OptionID {
				out.Value, out.SingleSelectOption = o.Name, optionAPI(o)
			}
		}
	case v.IterationID != nil:
		for _, it := range iterationsOf(f) {
			if it.ID == *v.IterationID {
				out.Value, out.Iteration = it.Title, iterationAPI(it)
			}
		}
	}
	return out
}

// itemsAPI renders items, with their issues as the request reads them,
// in a few queries for the lot. One whose issue it no longer reads is
// left out.
func (s *Server) itemsAPI(ctx context.Context, fields []db.ProjectField, items []db.ProjectItem) ([]api.ProjectItem, map[uuid.UUID]*itemIssue, error) {
	out := make([]api.ProjectItem, 0, len(items))
	metas := map[uuid.UUID]*itemIssue{}
	if len(items) == 0 {
		return out, metas, nil
	}
	ids, iids, who := make([]uuid.UUID, len(items)), idSet{}, idSet{}
	for n, it := range items {
		ids[n] = it.ID
		iids.add(it.IssueID)
		who.add(it.CreatorID)
	}
	vals, err := q(ctx).ProjectItemValues(ctx, ids)
	if err != nil {
		return nil, nil, internalError(err)
	}
	contents := map[uuid.UUID]itemContent{}
	if len(iids) > 0 {
		rows, err := q(ctx).ProjectItemIssues(ctx, iids.list())
		if err != nil {
			return nil, nil, internalError(err)
		}
		issues := make([]db.Issue, len(rows))
		for n, r := range rows {
			issues[n] = r.Issue
			who.add(r.Issue.AuthorID, r.Issue.ImportAuthorID)
		}
		lrows, err := q(ctx).IssueLabels(ctx, iids.list())
		if err != nil {
			return nil, nil, internalError(err)
		}
		arows, err := q(ctx).IssueAssignees(ctx, iids.list())
		if err != nil {
			return nil, nil, internalError(err)
		}
		for _, a := range arows {
			who.add(&a.PrincipalID)
		}
		pl, err := planningOf(ctx, issues)
		if err != nil {
			return nil, nil, err
		}
		// What getIssue shows of each one's relations, as the request reads
		// them: its parent, its sub-issues, the pull requests that close it,
		// and a pull request's reviewers.
		wholes := make([]api.Issue, len(issues))
		if err := relations(ctx, issues, wholes); err != nil {
			return nil, nil, err
		}
		pulls := []uuid.UUID{}
		for _, is := range issues {
			if is.Kind == "pull" {
				pulls = append(pulls, is.ID)
			}
		}
		reviewers, err := q(ctx).ReviewRequests(ctx, pulls)
		if err != nil {
			return nil, nil, internalError(err)
		}
		for _, r := range reviewers {
			who.add(&r.PrincipalID)
		}
		by, err := refs(ctx, who.list())
		if err != nil {
			return nil, nil, internalError(err)
		}
		may := s.issueRights(ctx)
		for n, r := range rows {
			is := r.Issue
			c := api.ProjectItemContent{Id: is.ID, Repository: api.RepositoryName{Owner: r.OwnerLogin, Name: r.RepoName}, Number: is.Number,
				PullRequest: is.Kind == "pull", Title: is.Title, State: api.IssueState(is.State), Draft: r.PullDraft, Merged: r.Merged,
				Confidential: is.Confidential, Author: bylineOf(by, is.AuthorID, is.ImportAuthorID), Assignees: []api.PrincipalRef{},
				Labels: []api.Label{}, CreatedAt: is.CreatedAt, UpdatedAt: is.UpdatedAt}
			if is.StateReason != nil {
				c.StateReason = api.StateReason(*is.StateReason)
			}
			if is.ClosedAt != nil {
				c.ClosedAt = *is.ClosedAt
			}
			if r.MilestoneTitle != nil {
				c.Milestone = *r.MilestoneTitle
			}
			if r.TypeName != nil {
				c.Type = *r.TypeName
			}
			for _, l := range lrows {
				if l.IssueID == is.ID {
					c.Labels = append(c.Labels, labelAPI(db.Label{ID: l.ID, Name: l.Name, Color: l.Color, Description: l.Description,
						Exclusive: l.Exclusive, ArchivedAt: l.ArchivedAt}))
				}
			}
			for _, a := range arows {
				if a.IssueID == is.ID {
					c.Assignees = append(c.Assignees, refOf(by, &a.PrincipalID))
				}
			}
			if c.ViewerCan.Edit, c.ViewerCan.Triage, err = may(r); err != nil {
				return nil, nil, err
			}
			whole := &wholes[n]
			pl.render(whole, is)
			c.IssueFieldValues = whole.IssueFieldValues
			c.Parent, c.SubIssuesSummary = whole.Parent, whole.SubIssuesSummary
			if is.Kind == "issue" {
				if c.LinkedPullRequests, err = closingLinks(ctx, is.ID); err != nil {
					return nil, nil, err
				}
			} else {
				c.Reviewers = []api.PrincipalRef{}
				for _, rv := range reviewers {
					if rv.IssueID == is.ID {
						c.Reviewers = append(c.Reviewers, refOf(by, &rv.PrincipalID))
					}
				}
			}
			contents[is.ID] = itemContent{api: c, meta: &itemIssue{id: is.ID, repo: is.RepoID, enterprise: r.RepoEnterprise, number: is.Number,
				owner: r.OwnerLogin, name: r.RepoName, pull: is.Kind == "pull", secret: is.Confidential}}
		}
		return renderItems(fields, items, vals, contents, by, metas), metas, nil
	}
	by, err := refs(ctx, who.list())
	if err != nil {
		return nil, nil, internalError(err)
	}
	return renderItems(fields, items, vals, nil, by, metas), metas, nil
}

// issueRights says what the caller may change of an item's issue itself,
// as getIssue's viewer_can does on its repo: edit (its title) and triage
// (its labels, assignees, milestone and issue fields). It is what the
// caller may do on the repo, whatever they may do on the project, read
// once a repo; the issue's own operations still decide.
func (s *Server) issueRights(ctx context.Context) func(db.ProjectItemIssuesRow) (edit, triage bool, err error) {
	p := principalFrom(ctx)
	perms := map[uuid.UUID][]string{}
	return func(r db.ProjectItemIssuesRow) (bool, bool, error) {
		is := r.Issue
		if p == nil || r.RepoArchived {
			return false, false, nil
		}
		have, ok := perms[is.RepoID]
		if !ok {
			var err error
			if have, err = q(ctx).RequestRepoPerms(ctx, is.RepoID); err != nil {
				return false, false, internalError(err)
			}
			perms[is.RepoID] = have
		}
		sc := scope{perms: have, p: p}
		if !sc.has("repo.issues.create") {
			return false, false, nil
		}
		triage := sc.triage()
		return triage || (sc.mine(is.AuthorID, is.OnBehalfOf) && is.LockedAt == nil), triage, nil
	}
}

type itemContent struct {
	api  api.ProjectItemContent
	meta *itemIssue
}

func renderItems(fields []db.ProjectField, items []db.ProjectItem, vals []db.ProjectItemValue, contents map[uuid.UUID]itemContent,
	by map[uuid.UUID]api.PrincipalRef, metas map[uuid.UUID]*itemIssue) []api.ProjectItem {
	out := make([]api.ProjectItem, 0, len(items))
	for _, it := range items {
		a := api.ProjectItem{Id: it.ID, ContentType: api.ItemDraftIssue, Archived: it.ArchivedAt != nil, Fields: []api.ProjectItemValue{},
			Creator: refOf(by, it.CreatorID), CreatedAt: it.CreatedAt, UpdatedAt: it.UpdatedAt}
		if it.ArchivedAt != nil {
			a.ArchivedAt = *it.ArchivedAt
		}
		if it.IssueID != nil {
			c, ok := contents[*it.IssueID]
			if !ok {
				continue
			}
			a.Content, a.ContentType = c.api, api.ItemIssue
			if c.api.PullRequest {
				a.ContentType = api.ItemPullRequest
			}
			metas[it.ID] = c.meta
		} else {
			a.Draft = api.ProjectDraft{Title: deref(it.DraftTitle), Body: deref(it.DraftBody)}
		}
		for _, f := range fields {
			for _, v := range vals {
				if v.ItemID == it.ID && v.FieldID == f.ID {
					a.Fields = append(a.Fields, itemValueAPI(f, v))
				}
			}
		}
		out = append(out, a)
	}
	return out
}

// itemOf is the project's item id, as the request reads it.
func itemOf(ctx context.Context, j project, id uuid.UUID) (db.ProjectItem, error) {
	it, err := q(ctx).GetProjectItem(ctx, db.GetProjectItemParams{ProjectID: j.ID, ID: id})
	if store.NotFound(err) {
		return it, problem(http.StatusNotFound, "not_found", "The project has no item "+id.String()+", or you can't read it.")
	}
	if err != nil {
		return it, internalError(err)
	}
	return it, nil
}

// oneItem renders item it, and what its events say of its issue.
func (s *Server) oneItem(ctx context.Context, fields []db.ProjectField, it db.ProjectItem) (api.ProjectItem, *itemIssue, error) {
	out, metas, err := s.itemsAPI(ctx, fields, []db.ProjectItem{it})
	if err != nil {
		return api.ProjectItem{}, nil, err
	}
	if len(out) == 0 {
		return api.ProjectItem{}, nil, notFound()
	}
	return out[0], metas[it.ID], nil
}

func itemAudited(ctx context.Context, j project, it db.ProjectItem, more map[string]any) {
	d := map[string]any{"item": it.ID}
	for k, v := range more {
		d[k] = v
	}
	projectAudited(ctx, j, d)
}

func (s *Server) ListProjectItems(ctx context.Context, req api.ListProjectItemsRequestObject) (api.ListProjectItemsResponseObject, error) {
	j, err := theProject(ctx)
	if err != nil {
		return nil, err
	}
	fields, err := q(ctx).ListProjectFields(ctx, j.ID)
	if err != nil {
		return nil, internalError(err)
	}
	off, err := pageOf(string(req.Params.Cursor))
	if err != nil {
		return nil, err
	}
	if off >= maxProjectItems {
		return nil, problem(http.StatusBadRequest, "too_far", "A project has at most "+strconv.Itoa(maxProjectItems)+" items.")
	}
	lim := limitOr(req.Params.Limit)
	// One more than the page, to know whether there is a next one without
	// counting.
	arg := db.ListProjectItemsParams{ProjectID: j.ID, Archived: req.Params.Archived, Today: pgtype.Date{Time: s.today(), Valid: true},
		Off: int32(off), Lim: int32(lim + 1), Counted: req.Params.Count} // #nosec G115 -- off is under maxProjectItems (50000), checked above; lim is at most 100, the limit parameter's maximum
	filters := []string{}
	if req.Params.View != 0 {
		v, err := viewOf(ctx, j, req.Params.View)
		if err != nil {
			return nil, err
		}
		arg.ViewID, filters = &v.ID, append(filters, v.Filter)
		if v.SortBy != nil {
			arg.SortKey, arg.Descending = *v.SortBy, v.SortDesc
		}
	}
	filters = append(filters, req.Params.Q)
	ts, err := s.viewTerms(ctx, j, fields, filters...)
	if err != nil {
		return nil, err
	}
	arg.Terms = termsJSON(ts)
	var by *db.ProjectField
	if req.Params.CountsBy != "" {
		f, ok := (&filterContext{fields: fields}).field(req.Params.CountsBy)
		if !ok || (f.Kind != string(api.ProjectFieldSingleSelect) && f.Kind != string(api.ProjectFieldIteration)) {
			return nil, problem(http.StatusBadRequest, "invalid_request", "counts_by is a single_select or iteration field of the project.")
		}
		by = &f
	}
	rows, err := q(ctx).ListProjectItems(ctx, arg)
	if err != nil {
		return nil, internalError(err)
	}
	page := api.ProjectItemPage{Items: []api.ProjectItem{}}
	if by != nil {
		if page.Counts, err = valueCounts(ctx, j, *by, arg); err != nil {
			return nil, err
		}
	}
	if req.Params.Count {
		total := 0
		page.TotalCount = &total
	}
	items := make([]db.ProjectItem, 0, len(rows))
	for _, r := range rows {
		if len(items) < lim {
			items = append(items, r.ProjectItem)
		}
		if req.Params.Count && r.Total >= 0 {
			*page.TotalCount = int(r.Total)
		}
	}
	if page.Items, _, err = s.itemsAPI(ctx, fields, items); err != nil {
		return nil, err
	}
	if len(rows) > lim && off+lim < maxProjectItems {
		page.NextCursor = encodeCursor(strconv.Itoa(off + lim))
	}
	return api.ListProjectItems200JSONResponse(page), nil
}

// valueCounts is how many of the items a list matches have each of
// field f's options or iterations, in the field's order, and none.
func valueCounts(ctx context.Context, j project, f db.ProjectField, arg db.ListProjectItemsParams) ([]api.ProjectValueCount, error) {
	rows, err := q(ctx).ProjectItemCounts(ctx, db.ProjectItemCountsParams{ProjectID: j.ID, Archived: arg.Archived, Terms: arg.Terms,
		Today: arg.Today, FieldID: f.ID})
	if err != nil {
		return nil, internalError(err)
	}
	n := map[uuid.UUID]int{}
	for _, r := range rows {
		n[r.ValueID] += int(r.N)
	}
	out := []api.ProjectValueCount{}
	if f.Kind == string(api.ProjectFieldIteration) {
		for _, it := range iterationsOf(f) {
			out = append(out, api.ProjectValueCount{Id: it.ID, Name: it.Title, Count: n[it.ID]})
		}
	} else {
		for _, o := range projectOptions(f) {
			out = append(out, api.ProjectValueCount{Id: o.ID, Name: o.Name, Count: n[o.ID]})
		}
	}
	return append(out, api.ProjectValueCount{Count: n[uuid.Nil]}), nil
}

func (s *Server) GetProjectItem(ctx context.Context, req api.GetProjectItemRequestObject) (api.GetProjectItemResponseObject, error) {
	j, err := theProject(ctx)
	if err != nil {
		return nil, err
	}
	it, err := itemOf(ctx, j, req.ItemId)
	if err != nil {
		return nil, err
	}
	fields, err := q(ctx).ListProjectFields(ctx, j.ID)
	if err != nil {
		return nil, internalError(err)
	}
	out, _, err := s.oneItem(ctx, fields, it)
	if err != nil {
		return nil, err
	}
	return api.GetProjectItem200JSONResponse(out), nil
}

// projectData is how a timeline entry names the project.
func projectData(j project) map[string]any {
	return map[string]any{"owner": j.OwnerLogin, "number": j.Number, "title": j.Title}
}

// projectTimeline writes an entry on the issue's timeline that only the
// project's readers read.
func (s *Server) projectTimeline(ctx context.Context, j project, it db.ProjectItem, kind string, data map[string]any) error {
	if it.IssueID == nil || it.RepoID == nil {
		return nil
	}
	if data == nil {
		data = map[string]any{}
	}
	data["project"] = projectData(j)
	b, err := json.Marshal(data)
	if err != nil {
		return internalError(err)
	}
	var actor, behalf *uuid.UUID
	if p := principalFrom(ctx); p != nil {
		actor, behalf = uuidPtr(p.ID), uuidPtr(p.OnBehalfOf)
	}
	if err := q(ctx).InsertProjectTimeline(ctx, db.InsertProjectTimelineParams{IssueID: *it.IssueID, RepoID: *it.RepoID, Kind: kind,
		ActorID: actor, OnBehalfOf: behalf, Data: b, At: s.now(), ProjectID: &j.ID}); err != nil {
		return internalError(err)
	}
	return nil
}

func (s *Server) AddProjectItem(ctx context.Context, req api.AddProjectItemRequestObject) (api.AddProjectItemResponseObject, error) {
	j, err := theProject(ctx)
	if err != nil {
		return nil, err
	}
	if j.ClosedAt != nil {
		return nil, problem(http.StatusConflict, "closed", "The project is closed: reopen it to add to it.")
	}
	b := *req.Body
	p := principalFrom(ctx)
	arg := db.AddProjectItemParams{ProjectID: j.ID, CreatorID: uuidPtr(p.ID), At: s.now()}
	switch {
	case b.Repository != "" && b.Number != 0 && b.Title == "" && b.Body == "":
		owner, name, _ := strings.Cut(b.Repository, "/")
		i, err := q(ctx).IssueByRepoNumber(ctx, db.IssueByRepoNumberParams{Owner: owner, Name: name, Number: b.Number})
		if store.NotFound(err) {
			return nil, problem(http.StatusNotFound, "not_found", "No issue "+b.Repository+"#"+strconv.FormatInt(b.Number, 10)+" that you can read.")
		}
		if err != nil {
			return nil, internalError(err)
		}
		arg.IssueID = &i.ID
	case b.Repository == "" && b.Number == 0 && strings.TrimSpace(b.Title) != "":
		t := strings.TrimSpace(b.Title)
		arg.DraftTitle, arg.DraftBody = &t, &b.Body
	default:
		return nil, problem(http.StatusBadRequest, "invalid_request", "Add an issue (repository and number) or a draft (title, and body).")
	}
	fields, err := q(ctx).ListProjectFields(ctx, j.ID)
	if err != nil {
		return nil, internalError(err)
	}
	it, err := q(ctx).AddProjectItem(ctx, arg)
	if store.NotFound(err) && arg.IssueID != nil {
		// It was there: as on GitHub, adding it again gives it back.
		if it, err = q(ctx).ProjectItemOfIssue(ctx, db.ProjectItemOfIssueParams{ProjectID: j.ID, IssueID: arg.IssueID}); err != nil {
			return nil, internalError(err)
		}
		out, _, err := s.oneItem(ctx, fields, it)
		if err != nil {
			return nil, err
		}
		return api.AddProjectItem200JSONResponse(out), nil
	}
	switch {
	case store.IsConstraint(err, "project_items_limit"):
		return nil, problem(http.StatusConflict, "too_many", "The project is full: it takes no more items.")
	case store.IsCode(err, "23503"):
		return nil, problem(http.StatusNotFound, "not_found", "No such issue that you can read.")
	case store.IsCode(err, "42501"):
		return nil, problem(http.StatusForbidden, "forbidden", "Adding to the project needs project.write.")
	case store.IsCode(err, "23514"):
		return nil, problem(http.StatusBadRequest, "invalid_request", "That isn't an item Hagane can keep.")
	case err != nil:
		return nil, internalError(err)
	}
	changed, err := s.setValues(ctx, j, fields, it, b.Fields)
	if err != nil {
		return nil, err
	}
	if err := s.projectTimeline(ctx, j, it, "added_to_project", nil); err != nil {
		return nil, err
	}
	if len(changed) > 0 {
		if it, err = itemOf(ctx, j, it.ID); err != nil {
			return nil, err
		}
	}
	out, meta, err := s.oneItem(ctx, fields, it)
	if err != nil {
		return nil, err
	}
	itemAudited(ctx, j, it, nil)
	emitItem(ctx, j, it, meta, "project_item.created", nil)
	return api.AddProjectItem201JSONResponse(out), nil
}

// valueChange is one field's value changed.
type valueChange struct {
	field    db.ProjectField
	from, to *uuid.UUID // a select's options
}

// setValues sets or clears the values in, in the order the rows are
// taken in everywhere: each field's, then its value's.
func (s *Server) setValues(ctx context.Context, j project, fields []db.ProjectField, it db.ProjectItem, in []api.SetProjectItemValue) ([]valueChange, error) {
	if len(in) == 0 {
		return nil, nil
	}
	fc := &filterContext{fields: fields}
	want := map[uuid.UUID]any{}
	order := []uuid.UUID{}
	for _, v := range in {
		f, ok := fc.field(strings.TrimSpace(v.Field))
		if !ok {
			return nil, problem(http.StatusBadRequest, "unknown_field", "The project has no field "+v.Field+".")
		}
		if _, seen := want[f.ID]; !seen {
			order = append(order, f.ID)
		}
		want[f.ID] = v.Value
	}
	slices.SortFunc(order, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	locked, err := q(ctx).LockProjectFields(ctx, db.LockProjectFieldsParams{ProjectID: j.ID, Ids: order})
	if err != nil {
		return nil, internalError(err)
	}
	vals, err := q(ctx).ProjectItemValues(ctx, []uuid.UUID{it.ID})
	if err != nil {
		return nil, internalError(err)
	}
	var out []valueChange
	for _, f := range locked {
		var was *db.ProjectItemValue
		for n := range vals {
			if vals[n].FieldID == f.ID {
				was = &vals[n]
			}
		}
		arg, clear, err := s.projectValue(f, want[f.ID])
		if err != nil {
			return nil, err
		}
		if clear {
			if was == nil {
				continue
			}
			if _, err := q(ctx).ClearProjectItemValue(ctx, db.ClearProjectItemValueParams{ItemID: it.ID, FieldID: f.ID}); err != nil {
				return nil, internalError(err)
			}
			out = append(out, valueChange{field: f, from: was.OptionID})
			continue
		}
		if was != nil && sameValue(*was, arg) {
			continue
		}
		arg.ItemID, arg.FieldID, arg.ProjectID, arg.At = it.ID, f.ID, j.ID, s.now()
		if err := q(ctx).SetProjectItemValue(ctx, arg); err != nil {
			if store.IsCode(err, "23514") || store.IsCode(err, "23503") {
				return nil, problem(http.StatusBadRequest, "invalid_value", "The field "+f.Name+" doesn't take that.")
			}
			return nil, internalError(err)
		}
		c := valueChange{field: f, to: arg.OptionID}
		if was != nil {
			c.from = was.OptionID
		}
		out = append(out, c)
	}
	return out, nil
}

func sameValue(v db.ProjectItemValue, a db.SetProjectItemValueParams) bool {
	eq := func(x, y *string) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }
	eqf := func(x, y *float64) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }
	equ := func(x, y *uuid.UUID) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }
	return eq(v.TextValue, a.TextValue) && eqf(v.NumberValue, a.NumberValue) && equ(v.OptionID, a.OptionID) &&
		equ(v.IterationID, a.IterationID) && v.DateValue.Valid == a.DateValue.Valid && v.DateValue.Time.Equal(a.DateValue.Time)
}

// projectValue is what field f keeps for v; clear when v is null or blank.
func (s *Server) projectValue(f db.ProjectField, v any) (db.SetProjectItemValueParams, bool, error) {
	var arg db.SetProjectItemValueParams
	bad := func(want string) error {
		return problem(http.StatusBadRequest, "invalid_value", "The field "+f.Name+" takes "+want+".")
	}
	if v == nil {
		return arg, true, nil
	}
	str, isStr := v.(string)
	str = strings.TrimSpace(str)
	if isStr && str == "" {
		return arg, true, nil
	}
	switch f.Kind {
	case string(api.ProjectFieldText):
		if !isStr || len([]rune(str)) > 1024 {
			return arg, false, bad("text of up to 1024 characters")
		}
		arg.TextValue = &str
	case string(api.ProjectFieldNumber):
		n, ok := v.(float64)
		if isStr {
			var err error
			n, err = strconv.ParseFloat(str, 64)
			ok = err == nil
		}
		if !ok || math.IsNaN(n) || math.IsInf(n, 0) {
			return arg, false, bad("a number")
		}
		arg.NumberValue = &n
	case string(api.ProjectFieldDate):
		d, err := time.Parse(time.DateOnly, str)
		if !isStr || err != nil {
			return arg, false, bad("a date, as YYYY-MM-DD")
		}
		arg.DateValue = pgtype.Date{Time: d, Valid: true}
	case string(api.ProjectFieldSingleSelect):
		if !isStr {
			return arg, false, bad("one of its options' names")
		}
		o, err := selectOption(f, str)
		if err != nil {
			return arg, false, err
		}
		arg.OptionID = &o
	default:
		if !isStr {
			return arg, false, bad("one of its iterations' titles, or @current, @next or @previous")
		}
		it, ok := pickIteration(iterationsOf(f), str, s.today())
		if !ok {
			return arg, false, bad("one of its iterations' titles, or @current, @next or @previous")
		}
		arg.IterationID = &it.ID
	}
	return arg, false, nil
}

func (s *Server) UpdateProjectItem(ctx context.Context, req api.UpdateProjectItemRequestObject) (api.UpdateProjectItemResponseObject, error) {
	j, err := theProject(ctx)
	if err != nil {
		return nil, err
	}
	it, err := itemOf(ctx, j, req.ItemId)
	if err != nil {
		return nil, err
	}
	fields, err := q(ctx).ListProjectFields(ctx, j.ID)
	if err != nil {
		return nil, internalError(err)
	}
	b := *req.Body
	if (b.Title != nil || b.Body != nil) && it.IssueID != nil {
		return nil, problem(http.StatusBadRequest, "not_draft", "Only a draft's title and body are the project's: change the issue's on the issue.")
	}
	// Status sets closed: its issue's row first, then the field's and the
	// value's, the order an issue's own close takes them in.
	closer, err := s.closingWorkflow(ctx, j, it, b.Fields)
	if err != nil {
		return nil, err
	}
	var issue *db.Issue
	if closer != nil {
		i, err := q(ctx).LockIssue(ctx, *it.IssueID)
		if err != nil && !store.NotFound(err) {
			return nil, internalError(err)
		}
		if err == nil {
			issue = &i
		}
	}
	arg := db.UpdateProjectItemParams{ProjectID: j.ID, ID: it.ID, DraftTitle: it.DraftTitle, DraftBody: it.DraftBody,
		ArchivedAt: it.ArchivedAt, Rank: it.Rank, At: s.now()}
	var typs []string
	if b.Title != nil {
		t := strings.TrimSpace(*b.Title)
		if t == "" {
			return nil, problem(http.StatusBadRequest, "invalid_request", "The title is blank.")
		}
		arg.DraftTitle = &t
	}
	if b.Body != nil {
		arg.DraftBody = b.Body
	}
	if b.Title != nil || b.Body != nil {
		typs = append(typs, "project_item.edited")
	}
	if b.Archived != nil && *b.Archived != (it.ArchivedAt != nil) {
		if *b.Archived {
			now := s.now()
			arg.ArchivedAt = &now
			typs = append(typs, "project_item.archived")
		} else {
			arg.ArchivedAt = nil
			typs = append(typs, "project_item.restored")
		}
	}
	var view *db.ProjectView
	if b.Move != nil {
		if b.Move.View != nil {
			v, err := viewOf(ctx, j, *b.Move.View)
			if err != nil {
				return nil, err
			}
			view = &v
		}
		rarg := db.ProjectRankAfterParams{ProjectID: j.ID, Moving: it.ID, After: b.Move.After}
		if view != nil {
			rarg.ViewID = &view.ID
		}
		r, err := q(ctx).ProjectRankAfter(ctx, rarg)
		if err != nil {
			return nil, internalError(err)
		}
		if !r.Room {
			// No room left between the two: space the ranks out, then ask again.
			if err := q(ctx).RespaceProjectRanks(ctx, db.RespaceProjectRanksParams{ProjectID: j.ID, ViewID: rarg.ViewID}); err != nil {
				return nil, internalError(err)
			}
			if r, err = q(ctx).ProjectRankAfter(ctx, rarg); err != nil {
				return nil, internalError(err)
			}
			if !r.Room {
				return nil, internalError(errors.New("projects: no room between ranks after respacing"))
			}
		}
		rank := r.Rank
		if !rank.Valid {
			return nil, problem(http.StatusBadRequest, "unknown_item", "The project has no item "+b.Move.After.String()+" that you can read.")
		}
		if view != nil {
			if err := q(ctx).SetProjectViewRank(ctx, db.SetProjectViewRankParams{ViewID: view.ID, ItemID: it.ID, ProjectID: j.ID, Rank: rank}); err != nil {
				return nil, internalError(err)
			}
		} else {
			arg.Rank = rank
		}
		typs = append(typs, "project_item.reordered")
	}
	if len(typs) > 0 {
		if it, err = q(ctx).UpdateProjectItem(ctx, arg); store.NotFound(err) {
			return nil, notFound()
		} else if store.IsCode(err, "23514") {
			return nil, problem(http.StatusBadRequest, "invalid_request", "That isn't an item Hagane can keep.")
		} else if err != nil {
			return nil, internalError(err)
		}
	}
	var changed []valueChange
	if b.Fields != nil {
		if changed, err = s.setValues(ctx, j, fields, it, *b.Fields); err != nil {
			return nil, err
		}
	}
	for _, c := range changed {
		if it.IssueID != nil && strings.EqualFold(c.field.Name, "status") && c.field.Kind == string(api.ProjectFieldSingleSelect) {
			d := map[string]any{"field": c.field.Name}
			if n := optionName(&c.field, c.from); n != "" {
				d["from"] = n
			}
			if n := optionName(&c.field, c.to); n != "" {
				d["to"] = n
			}
			if err := s.projectTimeline(ctx, j, it, "project_status_changed", d); err != nil {
				return nil, err
			}
		}
	}
	if closer != nil && issue != nil {
		for _, c := range changed {
			if c.field.ID == *closer.FieldID && c.to != nil && slices.Contains(closer.OptionIds, *c.to) {
				if err := s.statusCloses(ctx, *issue); err != nil {
					return nil, err
				}
			}
		}
	}
	if it, err = itemOf(ctx, j, it.ID); err != nil {
		return nil, err
	}
	out, meta, err := s.oneItem(ctx, fields, it)
	if err != nil {
		return nil, err
	}
	names := append([]string{}, typs...)
	for _, c := range changed {
		names = append(names, "field:"+c.field.ID.String())
	}
	itemAudited(ctx, j, it, map[string]any{"changed": names})
	for _, t := range typs {
		if t == "project_item.reordered" && view != nil {
			emitItem(ctx, j, it, meta, t, map[string]any{"view": view.Number})
			continue
		}
		emitItem(ctx, j, it, meta, t, nil)
	}
	for _, c := range changed {
		emitItem(ctx, j, it, meta, "project_item.edited", map[string]any{"changes": map[string]any{"field_value": map[string]any{
			"field_id": c.field.ID, "field_name": c.field.Name, "field_type": c.field.Kind}}})
	}
	return api.UpdateProjectItem200JSONResponse(out), nil
}

// closingWorkflow is the project's status_closes when it is on and sets
// may close item it's issue: one of the field it watches.
func (s *Server) closingWorkflow(ctx context.Context, j project, it db.ProjectItem, sets *[]api.SetProjectItemValue) (*db.ProjectWorkflow, error) {
	if it.IssueID == nil || sets == nil || len(*sets) == 0 {
		return nil, nil
	}
	w, err := q(ctx).GetProjectWorkflow(ctx, db.GetProjectWorkflowParams{ProjectID: j.ID, Kind: "status_closes"})
	if err != nil {
		return nil, internalError(err)
	}
	if !w.Enabled || w.FieldID == nil || len(w.OptionIds) == 0 {
		return nil, nil
	}
	return &w, nil
}

// statusCloses closes issue i, as updateIssue would for the caller, when
// they may, as a closing pull request does (hagane_close_issues): with
// repo.issues.read and repo.issues.create (updateIssue's) on its repo, as
// the credential narrows them, and then as someone who triages its repo,
// or its author. Anyone else moves the item and leaves the issue as it
// is, as does a pull request (it closes only through updatePull) or an
// issue closed already.
func (s *Server) statusCloses(ctx context.Context, i db.Issue) error {
	if i.Kind != "issue" || i.State != "open" {
		return nil
	}
	row, err := q(ctx).GetRepo(ctx, i.RepoID)
	if store.NotFound(err) {
		return nil
	}
	if err != nil {
		return internalError(err)
	}
	r := fromGetRepo(row)
	perms, err := q(ctx).RequestRepoPerms(ctx, i.RepoID)
	if err != nil {
		return internalError(err)
	}
	sc := scope{repo: r, rid: i.RepoID, perms: perms, p: principalFrom(ctx)}
	if r.Archived || r.Enterprise != sc.p.Enterprise || !sc.has("repo.issues.read") || !sc.has("repo.issues.create") ||
		!(sc.triage() || sc.mine(i.AuthorID, i.OnBehalfOf)) {
		return nil
	}
	closed := api.Closed
	return s.asRepo(ctx, r, perms, "updateIssue", func(ctx context.Context) error {
		_, err := s.UpdateIssue(ctx, api.UpdateIssueRequestObject{Owner: r.Owner, Repo: r.Name, Number: i.Number,
			Body: &api.UpdateIssueJSONRequestBody{State: &closed}})
		return err
	})
}

// asRepo runs f as a request about repo r with perms on it, as operation
// op would: it writes op's audit record, of the repo's org, beside the
// request's own (which it keeps), and sends the events f queues about r.
func (s *Server) asRepo(ctx context.Context, r *repoRow, perms []string, op string, f func(context.Context) error) error {
	st := stateFrom(ctx)
	org, resource, detail := st.orgID, st.resource, st.detail
	st.resource, st.detail = "", nil
	n := len(st.events)
	inner := context.WithValue(context.WithValue(ctx, repoKey, r), viewerKey, perms)
	err := f(inner)
	if err == nil {
		rec := AuditRecord{Event: specmeta.Operations[op].AuditEvent, Operation: op, Resource: "repo:" + r.ID, Detail: st.detail}
		if st.resource != "" {
			rec.Resource = st.resource
		}
		if err = s.record(inner, rec, ""); err != nil {
			err = internalError(err)
		}
	}
	st.orgID, st.resource, st.detail = org, resource, detail
	for k := n; k < len(st.events); k++ {
		if st.events[k].in == nil && st.events[k].org == uuid.Nil && st.events[k].project == nil {
			st.events[k].in = r
		}
	}
	return err
}

func (s *Server) DeleteProjectItem(ctx context.Context, req api.DeleteProjectItemRequestObject) (api.DeleteProjectItemResponseObject, error) {
	j, err := theProject(ctx)
	if err != nil {
		return nil, err
	}
	it, err := itemOf(ctx, j, req.ItemId)
	if err != nil {
		return nil, err
	}
	_, meta, err := s.oneItem(ctx, nil, it)
	if err != nil {
		return nil, err
	}
	n, err := q(ctx).DeleteProjectItem(ctx, db.DeleteProjectItemParams{ProjectID: j.ID, ID: it.ID})
	if err != nil {
		return nil, internalError(err)
	}
	if n == 0 {
		return nil, notFound()
	}
	if err := s.projectTimeline(ctx, j, it, "removed_from_project", nil); err != nil {
		return nil, err
	}
	itemAudited(ctx, j, it, nil)
	emitItem(ctx, j, it, meta, "project_item.deleted", nil)
	return api.DeleteProjectItem204Response{}, nil
}

func (s *Server) ConvertProjectItem(ctx context.Context, req api.ConvertProjectItemRequestObject) (api.ConvertProjectItemResponseObject, error) {
	j, err := theProject(ctx)
	if err != nil {
		return nil, err
	}
	it, err := itemOf(ctx, j, req.ItemId)
	if err != nil {
		return nil, err
	}
	if it.IssueID != nil {
		return nil, problem(http.StatusConflict, "not_draft", "The item is an issue already.")
	}
	owner, name, _ := strings.Cut(strings.TrimSpace(req.Body.Repository), "/")
	row, err := q(ctx).RepoByName(ctx, db.RepoByNameParams{Owner: owner, Name: name})
	if store.NotFound(err) {
		return nil, problem(http.StatusNotFound, "not_found", "No repository "+req.Body.Repository+" that you can see.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	r := fromGetRepo(db.GetRepoRow(row))
	perms, err := q(ctx).RequestRepoPerms(ctx, row.ID)
	if err != nil {
		return nil, internalError(err)
	}
	if !slices.Contains(perms, "repo.metadata.read") {
		return nil, problem(http.StatusNotFound, "not_found", "No repository "+req.Body.Repository+" that you can see.")
	}
	if !slices.Contains(perms, "repo.issues.create") {
		return nil, problem(http.StatusForbidden, "forbidden", "Opening an issue there needs repo.issues.create.")
	}
	if r.Enterprise != principalFrom(ctx).Enterprise {
		return nil, problem(http.StatusForbidden, "forbidden", "A draft becomes an issue of a repository of your enterprise.")
	}
	var created api.Issue
	err = s.asRepo(ctx, r, perms, "createIssue", func(ctx context.Context) error {
		res, err := s.CreateIssue(ctx, api.CreateIssueRequestObject{Owner: r.Owner, Repo: r.Name,
			Body: &api.CreateIssueJSONRequestBody{Title: deref(it.DraftTitle), Body: deref(it.DraftBody)}})
		if err != nil {
			return err
		}
		created = api.Issue(res.(api.CreateIssue201JSONResponse))
		return nil
	})
	if err != nil {
		return nil, err
	}
	// auto_add may have added the new issue already: the draft is it.
	if dup, err := q(ctx).ProjectItemOfIssue(ctx, db.ProjectItemOfIssueParams{ProjectID: j.ID, IssueID: &created.Id}); err == nil {
		if _, err := q(ctx).DeleteProjectItem(ctx, db.DeleteProjectItemParams{ProjectID: j.ID, ID: dup.ID}); err != nil {
			return nil, internalError(err)
		}
	} else if !store.NotFound(err) {
		return nil, internalError(err)
	}
	if it, err = q(ctx).ConvertProjectItem(ctx, db.ConvertProjectItemParams{ProjectID: j.ID, ID: it.ID, IssueID: &created.Id, At: s.now()}); err != nil {
		if store.NotFound(err) {
			return nil, notFound()
		}
		return nil, internalError(err)
	}
	if err := s.projectTimeline(ctx, j, it, "converted_from_draft", nil); err != nil {
		return nil, err
	}
	fields, err := q(ctx).ListProjectFields(ctx, j.ID)
	if err != nil {
		return nil, internalError(err)
	}
	out, meta, err := s.oneItem(ctx, fields, it)
	if err != nil {
		return nil, err
	}
	itemAudited(ctx, j, it, map[string]any{"issue": created.Id})
	emitItem(ctx, j, it, meta, "project_item.converted", nil)
	return api.ConvertProjectItem200JSONResponse(out), nil
}
