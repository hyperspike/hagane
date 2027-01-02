package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Org labels and issue transfer (docs/design/everyday.md, D5, 00266,
// 00267).

func orgLabelAPI(l db.OrgLabel) api.OrgLabel {
	return api.OrgLabel{Id: l.ID, Name: l.Name, Color: l.Color, Description: l.Description, Exclusive: l.Exclusive}
}

func orgLabelTaken(name string) error {
	return problem(http.StatusConflict, "label_exists", "The org already has a label named "+name+".")
}

func (s *Server) ListOrgLabels(ctx context.Context, req api.ListOrgLabelsRequestObject) (api.ListOrgLabelsResponseObject, error) {
	oid, err := planningOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	off, err := pageOffset(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	lim := limitOr(req.Params.Limit)
	rows, err := q(ctx).OrgLabels(ctx, db.OrgLabelsParams{OrgID: oid, Off: int32(off), Lim: int32(lim + 1)}) // #nosec G115 -- pageOffset keeps off under MaxInt32 less a page; lim is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	page := api.OrgLabelPage{Items: []api.OrgLabel{}}
	if len(rows) > lim {
		rows, page.NextCursor = rows[:lim], encodeCursor(strconv.Itoa(off+lim))
	}
	for _, l := range rows {
		page.Items = append(page.Items, orgLabelAPI(l))
	}
	return api.ListOrgLabels200JSONResponse(page), nil
}

func (s *Server) CreateOrgLabel(ctx context.Context, req api.CreateOrgLabelRequestObject) (api.CreateOrgLabelResponseObject, error) {
	oid, err := planningOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	b := req.Body
	name := strings.TrimSpace(b.Name)
	if name == "" {
		return nil, problem(http.StatusBadRequest, "invalid_request", "The name is blank.")
	}
	l, err := q(ctx).CreateOrgLabel(ctx, db.CreateOrgLabelParams{OrgID: oid, Name: name, Color: normColor(b.Color),
		Description: b.Description, Exclusive: b.Exclusive, At: s.now()})
	switch {
	case store.IsUniqueViolation(err, "org_labels_name"):
		return nil, orgLabelTaken(name)
	case err != nil:
		return nil, internalError(err)
	}
	planningAudited(ctx, oid, "org_label:"+l.ID.String(), l.Name)
	return api.CreateOrgLabel201JSONResponse(orgLabelAPI(l)), nil
}

func (s *Server) UpdateOrgLabel(ctx context.Context, req api.UpdateOrgLabelRequestObject) (api.UpdateOrgLabelResponseObject, error) {
	oid, err := planningOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	l, err := q(ctx).OrgLabel(ctx, db.OrgLabelParams{ID: req.LabelId, OrgID: oid})
	if store.NotFound(err) {
		return nil, problem(http.StatusNotFound, "not_found", "The org has no such label.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	b := req.Body
	arg := db.UpdateOrgLabelParams{ID: l.ID, OrgID: oid, Name: l.Name, Color: l.Color, Description: l.Description, Exclusive: l.Exclusive, At: s.now()}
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
	was := l.Name
	l, err = q(ctx).UpdateOrgLabel(ctx, arg)
	switch {
	case store.IsUniqueViolation(err, "org_labels_name"):
		return nil, orgLabelTaken(arg.Name)
	case err != nil:
		return nil, internalError(err)
	}
	planningAudited(ctx, oid, "org_label:"+l.ID.String(), l.Name)
	stateFrom(ctx).detail["was"] = was
	return api.UpdateOrgLabel200JSONResponse(orgLabelAPI(l)), nil
}

func (s *Server) DeleteOrgLabel(ctx context.Context, req api.DeleteOrgLabelRequestObject) (api.DeleteOrgLabelResponseObject, error) {
	oid, err := planningOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	l, err := q(ctx).OrgLabel(ctx, db.OrgLabelParams{ID: req.LabelId, OrgID: oid})
	if store.NotFound(err) {
		return nil, problem(http.StatusNotFound, "not_found", "The org has no such label.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	if _, err := q(ctx).DeleteOrgLabel(ctx, db.DeleteOrgLabelParams{ID: l.ID, OrgID: oid}); err != nil {
		return nil, internalError(err)
	}
	planningAudited(ctx, oid, "org_label:"+l.ID.String(), l.Name)
	return api.DeleteOrgLabel204Response{}, nil
}

// --- transfer ---

func (s *Server) TransferIssue(ctx context.Context, req api.TransferIssueRequestObject) (api.TransferIssueResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	if !sc.triage() {
		return nil, needTriage("Transferring an issue")
	}
	i, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	owner, name, _ := strings.Cut(req.Body.Repository, "/")
	dst, err := q(ctx).RepoByName(ctx, db.RepoByNameParams{Owner: owner, Name: name})
	if store.NotFound(err) {
		return nil, problem(http.StatusNotFound, "not_found", "There's no repository "+req.Body.Repository+", or you can't see it.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	n, err := q(ctx).TransferIssue(ctx, db.TransferIssueParams{IssueID: i.ID, Target: dst.ID})
	if err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) {
			switch pe.Code {
			case "HG404":
				return nil, problem(http.StatusNotFound, "not_found", "There's no repository "+req.Body.Repository+", or you can't see it.")
			case "HG403":
				return nil, problem(http.StatusForbidden, "forbidden", pe.Message)
			case "HG409":
				return nil, problem(http.StatusConflict, "transfer_refused", pe.Message)
			case "HGHLD":
				return nil, problem(http.StatusConflict, "legal_hold", "A legal hold covers this repository: its issues stay in it.")
			}
		}
		return nil, internalError(err)
	}
	from := i.Number
	// The issue, read where it is now.
	i, err = q(ctx).GetIssue(ctx, db.GetIssueParams{RepoID: dst.ID, Number: n})
	if err != nil {
		return nil, internalError(err)
	}
	perms, err := q(ctx).RequestRepoPerms(ctx, dst.ID)
	if err != nil {
		return nil, internalError(err)
	}
	out, err := s.issueAPI(ctx, scope{repo: &repoRow{ID: dst.ID.String(), Name: dst.Name, Owner: owner, Visibility: dst.Visibility, Archived: dst.Archived},
		rid: dst.ID, perms: perms, p: sc.p}, i)
	if err != nil {
		return nil, err
	}
	issueAudited(ctx, i, map[string]any{"from_repo": sc.rid.String(), "from_number": from, "to_repo": dst.ID.String(), "to_number": n})
	issueEventFor(ctx, "issue.transferred", issuePerm(i.Confidential), out, map[string]any{"from_number": from, "to": req.Body.Repository})
	return api.TransferIssue200JSONResponse(out), nil
}

// forwarded answers a request for an issue that moved away: 301 to where
// it is, if the caller sees it there; else the usual 404.
func (s *Server) forwarded(ctx context.Context, sc scope, number int64, missing error) error {
	f, err := q(ctx).IssueForward(ctx, db.IssueForwardParams{RepoID: sc.rid, Number: number})
	if store.NotFound(err) {
		return missing
	}
	if err != nil {
		return internalError(err)
	}
	p := problem(http.StatusMovedPermanently, "moved", "The issue moved to "+f.Owner+"/"+f.Repo+"#"+strconv.FormatInt(f.Number, 10)+".")
	p.Header = http.Header{"Location": {mountFrom(ctx) + "/repos/" + url.PathEscape(f.Owner) + "/" + url.PathEscape(f.Repo) + "/issues/" + strconv.FormatInt(f.Number, 10)}}
	return p
}

// countDownload counts one download of a release's file, or of its source
// (archive) when tag is a release's. It runs beside the request, whose
// transaction a read keeps read-only: a count that fails is logged, not
// the download's failure.
func (s *Server) countDownload(ctx context.Context, archive bool, tag, what string) {
	r := s.repoFrom(ctx)
	if r == nil || s.store == nil {
		return
	}
	if _, err := s.store.Pool.Exec(context.WithoutCancel(ctx), `SELECT hagane_count_download($1, $2, $3, $4)`, r.ID, tag, archive, what); err != nil {
		slog.WarnContext(ctx, "server: a download wasn't counted", "repo", r.ID, "tag", tag, "err", err)
	}
}
