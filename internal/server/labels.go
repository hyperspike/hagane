package server

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// A repo's labels and milestones (00036), managed with repo.labels.write.

func normColor(c string) string { return "#" + strings.ToLower(strings.TrimPrefix(c, "#")) }

func labelTaken(name string) error {
	return problem(http.StatusConflict, "label_exists", "The repository already has a label named "+name+", its own or the org's.")
}

// orgLabelHere refuses changing the org's label in one repository; it can
// be archived here, which hides it from this repository's pickers.
func orgLabelHere(name string) error {
	return problem(http.StatusConflict, "org_label", name+" is the org's label: change or delete it in the org's settings. It can be archived here.")
}

func labelEvent(ctx context.Context, typ string, l api.Label, changes map[string]any) {
	p := map[string]any{"label": l}
	if changes != nil {
		p["changes"] = changes
	}
	emit(ctx, typ, "repo.issues.read", p)
}

func (s *Server) ListLabels(ctx context.Context, req api.ListLabelsRequestObject) (api.ListLabelsResponseObject, error) {
	sc := s.issueScope(ctx)
	off, err := pageOffset(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	lim := limitOr(req.Params.Limit)
	rows, err := q(ctx).ListLabels(ctx, db.ListLabelsParams{RepoID: sc.rid, Off: int32(off), Lim: int32(lim + 1)}) // #nosec G115 -- pageOffset keeps off under MaxInt32 less a page; lim is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	page := api.LabelPage{Items: []api.Label{}}
	if len(rows) > lim {
		rows, page.NextCursor = rows[:lim], encodeCursor(strconv.Itoa(off+lim))
	}
	for _, l := range rows {
		page.Items = append(page.Items, labelAPI(l))
	}
	return api.ListLabels200JSONResponse(page), nil
}

func (s *Server) CreateLabel(ctx context.Context, req api.CreateLabelRequestObject) (api.CreateLabelResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	b := req.Body
	name := strings.TrimSpace(b.Name)
	if name == "" {
		return nil, problem(http.StatusBadRequest, "invalid_request", "The name is blank.")
	}
	l, err := q(ctx).CreateLabel(ctx, db.CreateLabelParams{RepoID: sc.rid, Name: name, Color: normColor(b.Color),
		Description: b.Description, Exclusive: b.Exclusive, At: s.now()})
	switch {
	case store.IsUniqueViolation(err, "labels_name"):
		return nil, labelTaken(name)
	case err != nil:
		return nil, internalError(err)
	}
	out := labelAPI(l)
	st := stateFrom(ctx)
	st.resource, st.detail = "label:"+l.ID.String(), map[string]any{"name": l.Name}
	labelEvent(ctx, "label.created", out, nil)
	return api.CreateLabel201JSONResponse(out), nil
}

func (s *Server) UpdateLabel(ctx context.Context, req api.UpdateLabelRequestObject) (api.UpdateLabelResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	l, err := q(ctx).GetLabel(ctx, db.GetLabelParams{RepoID: sc.rid, ID: req.LabelId})
	if store.NotFound(err) {
		return nil, problem(http.StatusNotFound, "not_found", "The repository has no such label.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	b := req.Body
	if l.OrgLabelID != nil && (b.Name != nil || b.Color != nil || b.Description != nil || b.Exclusive != nil) {
		return nil, orgLabelHere(l.Name)
	}
	was := labelAPI(l)
	arg := db.UpdateLabelParams{ID: l.ID, RepoID: sc.rid, Name: l.Name, Color: l.Color, Description: l.Description,
		Exclusive: l.Exclusive, ArchivedAt: l.ArchivedAt, At: s.now()}
	if b.Name != nil {
		if arg.Name = strings.TrimSpace(*b.Name); arg.Name == "" {
			return nil, problem(http.StatusBadRequest, "invalid_request", "The name is blank.")
		}
	}
	if b.Color != nil {
		arg.Color = normColor(*b.Color)
	}
	if b.Description != nil {
		arg.Description = *b.Description
	}
	if b.Exclusive != nil {
		arg.Exclusive = *b.Exclusive
	}
	if b.Archived != nil {
		switch now := s.now(); {
		case *b.Archived && l.ArchivedAt == nil:
			arg.ArchivedAt = &now
		case !*b.Archived:
			arg.ArchivedAt = nil
		}
	}
	l, err = q(ctx).UpdateLabel(ctx, arg)
	switch {
	case store.IsUniqueViolation(err, "labels_name"):
		return nil, labelTaken(arg.Name)
	case err != nil:
		return nil, internalError(err)
	}
	out := labelAPI(l)
	st := stateFrom(ctx)
	st.resource, st.detail = "label:"+l.ID.String(), map[string]any{"name": l.Name, "was": was}
	labelEvent(ctx, "label.edited", out, map[string]any{"from": was})
	return api.UpdateLabel200JSONResponse(out), nil
}

func (s *Server) DeleteLabel(ctx context.Context, req api.DeleteLabelRequestObject) (api.DeleteLabelResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	l, err := q(ctx).GetLabel(ctx, db.GetLabelParams{RepoID: sc.rid, ID: req.LabelId})
	if store.NotFound(err) {
		return nil, problem(http.StatusNotFound, "not_found", "The repository has no such label.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	if l.OrgLabelID != nil {
		return nil, orgLabelHere(l.Name)
	}
	if _, err := q(ctx).DeleteLabel(ctx, db.DeleteLabelParams{ID: l.ID, RepoID: sc.rid}); err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "label:"+l.ID.String(), map[string]any{"name": l.Name}
	labelEvent(ctx, "label.deleted", labelAPI(l), nil)
	return api.DeleteLabel204Response{}, nil
}

// --- milestones ---

func milestoneTaken(title string) error {
	return problem(http.StatusConflict, "milestone_exists", "The repository already has a milestone titled "+title+".")
}

func dateOf(d *api.CreateMilestone) pgtype.Date {
	var zero time.Time
	if d.DueOn.Time == zero {
		return pgtype.Date{}
	}
	return pgtype.Date{Time: d.DueOn.Time, Valid: true}
}

func (s *Server) milestone(ctx context.Context, sc scope, id uuid.UUID) (api.Milestone, error) {
	m, err := s.milestoneOf(ctx, sc, id)
	if err != nil {
		return api.Milestone{}, err
	}
	out := []api.Milestone{milestoneAPI(m.ID, m.Title, m.Description, m.DueOn, m.State, m.ClosedAt, m.CreatedAt, m.UpdatedAt,
		m.OpenIssues, m.ClosedIssues)}
	if err := milestonesTime(ctx, out); err != nil {
		return api.Milestone{}, err
	}
	return out[0], nil
}

func milestoneEvent(ctx context.Context, typ string, m api.Milestone) {
	emit(ctx, typ, "repo.issues.read", map[string]any{"milestone": m})
}

func (s *Server) ListMilestones(ctx context.Context, req api.ListMilestonesRequestObject) (api.ListMilestonesResponseObject, error) {
	sc := s.issueScope(ctx)
	off, err := pageOffset(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	lim := limitOr(req.Params.Limit)
	state := string(req.Params.State)
	if state == "" {
		state = "open"
	}
	rows, err := q(ctx).ListMilestones(ctx, db.ListMilestonesParams{RepoID: sc.rid, State: state, Off: int32(off), Lim: int32(lim + 1)}) // #nosec G115 -- pageOffset keeps off under MaxInt32 less a page; lim is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	page := api.MilestonePage{Items: []api.Milestone{}}
	if len(rows) > lim {
		rows, page.NextCursor = rows[:lim], encodeCursor(strconv.Itoa(off+lim))
	}
	for _, m := range rows {
		page.Items = append(page.Items, milestoneAPI(m.ID, m.Title, m.Description, m.DueOn, m.State, m.ClosedAt, m.CreatedAt,
			m.UpdatedAt, m.OpenIssues, m.ClosedIssues))
	}
	if err := milestonesTime(ctx, page.Items); err != nil {
		return nil, err
	}
	return api.ListMilestones200JSONResponse(page), nil
}

func (s *Server) CreateMilestone(ctx context.Context, req api.CreateMilestoneRequestObject) (api.CreateMilestoneResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	b := req.Body
	title := strings.TrimSpace(b.Title)
	if title == "" {
		return nil, problem(http.StatusBadRequest, "invalid_request", "The title is blank.")
	}
	id, err := q(ctx).CreateMilestone(ctx, db.CreateMilestoneParams{RepoID: sc.rid, Title: title, Description: b.Description,
		DueOn: dateOf(b), At: s.now()})
	switch {
	case store.IsUniqueViolation(err, "milestones_title"):
		return nil, milestoneTaken(title)
	case err != nil:
		return nil, internalError(err)
	}
	out, err := s.milestone(ctx, sc, id)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "milestone:"+id.String(), map[string]any{"title": title}
	milestoneEvent(ctx, "milestone.created", out)
	return api.CreateMilestone201JSONResponse(out), nil
}

func (s *Server) UpdateMilestone(ctx context.Context, req api.UpdateMilestoneRequestObject) (api.UpdateMilestoneResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	m, err := s.milestoneOf(ctx, sc, req.MilestoneId)
	if err != nil {
		if p, ok := err.(*Problem); ok && p.Code == "unknown_milestone" {
			return nil, problem(http.StatusNotFound, "not_found", "The repository has no such milestone.")
		}
		return nil, err
	}
	b := req.Body
	arg := db.UpdateMilestoneParams{ID: m.ID, RepoID: sc.rid, Title: m.Title, Description: m.Description, DueOn: m.DueOn,
		State: m.State, ClosedAt: m.ClosedAt, At: s.now()}
	if b.Title != nil {
		if arg.Title = strings.TrimSpace(*b.Title); arg.Title == "" {
			return nil, problem(http.StatusBadRequest, "invalid_request", "The title is blank.")
		}
	}
	if b.Description != nil {
		arg.Description = *b.Description
	}
	if b.DueOn != nil {
		arg.DueOn = pgtype.Date{Time: b.DueOn.Time, Valid: true}
	}
	if b.ClearDueOn != nil && *b.ClearDueOn {
		arg.DueOn = pgtype.Date{}
	}
	if b.State != nil && string(*b.State) != m.State {
		arg.State = string(*b.State)
		if *b.State == api.Closed {
			now := s.now()
			arg.ClosedAt = &now
		} else {
			arg.ClosedAt = nil
		}
	}
	_, err = q(ctx).UpdateMilestone(ctx, arg)
	switch {
	case store.IsUniqueViolation(err, "milestones_title"):
		return nil, milestoneTaken(arg.Title)
	case err != nil:
		return nil, internalError(err)
	}
	out, err := s.milestone(ctx, sc, m.ID)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "milestone:"+m.ID.String(), map[string]any{"title": out.Title}
	milestoneEvent(ctx, "milestone.edited", out)
	return api.UpdateMilestone200JSONResponse(out), nil
}

func (s *Server) DeleteMilestone(ctx context.Context, req api.DeleteMilestoneRequestObject) (api.DeleteMilestoneResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	out, err := s.milestone(ctx, sc, req.MilestoneId)
	if err != nil {
		if p, ok := err.(*Problem); ok && p.Code == "unknown_milestone" {
			return nil, problem(http.StatusNotFound, "not_found", "The repository has no such milestone.")
		}
		return nil, err
	}
	if _, err := q(ctx).DeleteMilestone(ctx, db.DeleteMilestoneParams{ID: out.Id, RepoID: sc.rid}); err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "milestone:"+out.Id.String(), map[string]any{"title": out.Title}
	milestoneEvent(ctx, "milestone.deleted", out)
	return api.DeleteMilestone204Response{}, nil
}
