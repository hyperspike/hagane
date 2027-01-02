package server

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Abuse reports, hidden comments and org blocks
// (docs/design/impersonation-and-abuse.md). The database routes a report,
// keeps to the limits, and decides who may see and decide it
// (hagane_abuse_report, hagane_abuse_decide); the server finds what is
// reported as the reporter sees it.

const excerptMax = 4000

// abuseTarget is what a report is about, found as the reporter sees it.
type abuseTarget struct {
	repo, issue, comment, subject *uuid.UUID
	pkg                           *string
	label, excerpt                string
}

func (s *Server) findAbuseTarget(ctx context.Context, t api.AbuseTarget) (abuseTarget, error) {
	var out abuseTarget
	gone := func(what string) error {
		return problem(http.StatusNotFound, "not_found", "There is no such "+what+" that you can see.")
	}
	if t.Kind == api.AbuseTargetUser {
		if t.Login == "" {
			return out, invalid("target.login", "the person reported")
		}
		id, err := q(ctx).PrincipalByLogin(ctx, t.Login)
		if store.NotFound(err) {
			return out, gone("person")
		} else if err != nil {
			return out, internalError(err)
		}
		out.subject, out.label = &id, t.Login
		return out, nil
	}
	owner, name, ok := strings.Cut(t.Repo, "/")
	if !ok || owner == "" || name == "" {
		return out, invalid("target.repo", "owner/name")
	}
	a, err := q(ctx).AuthorizeRepo(ctx, db.AuthorizeRepoParams{Owner: owner, Name: name})
	if store.NotFound(err) || (err == nil && (a.Deleted || !slices.Contains(a.Effective, "repo.metadata.read"))) {
		return out, gone("repo")
	} else if err != nil {
		return out, internalError(err)
	}
	out.repo, out.label = &a.RepoID, owner+"/"+name
	switch t.Kind {
	case api.AbuseTargetRepo:
		row, err := q(ctx).GetRepo(ctx, a.RepoID)
		if err != nil {
			return out, internalError(err)
		}
		out.excerpt = fromGetRepo(row).Description
	case api.AbuseTargetPackage:
		pkg := t.Package
		out.pkg = &pkg
		if pkg != "" {
			out.label += "/" + pkg
		}
		out.label = "package " + out.label
	case api.AbuseTargetIssue, api.AbuseTargetComment:
		if t.Number < 1 {
			return out, invalid("target.number", "the issue's or pull request's number")
		}
		i, err := q(ctx).GetIssue(ctx, db.GetIssueParams{RepoID: a.RepoID, Number: t.Number})
		if store.NotFound(err) {
			return out, gone("issue or pull request")
		} else if err != nil {
			return out, internalError(err)
		}
		out.issue, out.label = &i.ID, out.label+"#"+strconv.FormatInt(i.Number, 10)
		out.subject, out.excerpt = contentAuthor(i.AuthorID, i.OnBehalfOf), i.Title+"\n\n"+i.Body
		if t.Kind == api.AbuseTargetComment {
			if t.CommentId == uuid.Nil {
				return out, invalid("target.comment_id", "the comment reported")
			}
			c, err := s.getComment(ctx, i, t.CommentId)
			if err != nil {
				return out, err
			}
			out.comment, out.label = &c.ID, out.label+" (a comment)"
			out.subject, out.excerpt = contentAuthor(c.AuthorID, c.OnBehalfOf), c.Body
		}
	default:
		return out, invalid("target.kind", "repo, issue, comment, user or package")
	}
	if r := []rune(out.excerpt); len(r) > excerptMax {
		out.excerpt = string(r[:excerptMax])
	}
	return out, nil
}

// contentAuthor is whom content is about: its author, or the person an agent
// author acted for.
func contentAuthor(author, onBehalf *uuid.UUID) *uuid.UUID {
	if onBehalf != nil {
		return onBehalf
	}
	return author
}

func (s *Server) CreateAbuseReport(ctx context.Context, req api.CreateAbuseReportRequestObject) (api.CreateAbuseReportResponseObject, error) {
	b := req.Body
	if p := principalFrom(ctx); p == nil || p.Kind != "user" {
		return nil, problem(http.StatusForbidden, "not_a_person", "Only a person reports: never a bot or an agent.")
	}
	details := strings.TrimSpace(b.Details)
	if b.Category == api.AbuseOther && details == "" {
		return nil, invalid("details", "what's wrong, for other")
	}
	t, err := s.findAbuseTarget(ctx, b.Target)
	if err != nil {
		return nil, err
	}
	r, err := q(ctx).CreateAbuseReport(ctx, db.CreateAbuseReportParams{Kind: string(b.Target.Kind), RepoID: t.repo, IssueID: t.issue,
		CommentID: t.comment, Package: t.pkg, SubjectID: t.subject, Label: t.label, Excerpt: t.excerpt, Category: string(b.Category),
		Details: details, At: s.now()})
	switch {
	case store.IsCode(err, "P0002"):
		return nil, problem(http.StatusNotFound, "not_found", "There is no such thing that you can see.")
	case store.IsUniqueViolation(err, "abuse_reports_one_open"):
		return nil, problem(http.StatusConflict, "open", "You have reported it already; that report is still open.")
	case store.IsConstraint(err, "abuse_reports_self"):
		return nil, problem(http.StatusConflict, "self", "You can't report yourself.")
	case store.IsConstraint(err, "abuse_reports_rate"):
		return nil, rateProblem(err)
	case store.IsCode(err, "42501"):
		return nil, problem(http.StatusForbidden, "not_a_person", "Only a person reports: never a bot or an agent.")
	case err != nil:
		return nil, internalError(err)
	}
	out, err := s.abuseReportAPI(ctx, r.ID, false)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource = "abuse_report:" + r.ID.String()
	if r.OrgID != nil {
		st.orgID = *r.OrgID
	}
	// Not the details: they may say personal things.
	st.detail = map[string]any{"report": r.ID, "target": b.Target.Kind, "label": r.TargetLabel, "category": r.Category, "route": r.Route}
	return api.CreateAbuseReport201JSONResponse(out), nil
}

// rateProblem is 429 for a reporter past their limit, with when another
// report will be taken (the function's detail, in seconds).
func rateProblem(err error) *Problem {
	retry := "3600"
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Detail != "" {
		retry = pg.Detail
	}
	p := problem(http.StatusTooManyRequests, "rate_limited", "You have reported a lot just now: at most 10 an hour and 50 a day.")
	p.Header = http.Header{"Retry-After": {retry}}
	return p
}

func (s *Server) ListMyAbuseReports(ctx context.Context, req api.ListMyAbuseReportsRequestObject) (api.ListMyAbuseReportsResponseObject, error) {
	out, err := s.abuseReports(ctx, db.ListAbuseReportsParams{Mine: true, State: "all"}, req.Params.Cursor, req.Params.Limit, false)
	if err != nil {
		return nil, err
	}
	return api.ListMyAbuseReports200JSONResponse(out), nil
}

func (s *Server) ListRepoAbuseReports(ctx context.Context, req api.ListRepoAbuseReportsRequestObject) (api.ListRepoAbuseReportsResponseObject, error) {
	rid := uuid.MustParse(s.repoFrom(ctx).ID)
	out, err := s.abuseReports(ctx, db.ListAbuseReportsParams{RepoID: &rid, State: stateOr(string(req.Params.State))},
		req.Params.Cursor, req.Params.Limit, true)
	if err != nil {
		return nil, err
	}
	return api.ListRepoAbuseReports200JSONResponse(out), nil
}

func (s *Server) ListEnterpriseAbuseReports(ctx context.Context, req api.ListEnterpriseAbuseReportsRequestObject) (api.ListEnterpriseAbuseReportsResponseObject, error) {
	out, err := s.abuseReports(ctx, db.ListAbuseReportsParams{Route: string(req.Params.Route), State: stateOr(string(req.Params.State))},
		req.Params.Cursor, req.Params.Limit, true)
	if err != nil {
		return nil, err
	}
	return api.ListEnterpriseAbuseReports200JSONResponse(out), nil
}

func stateOr(s string) string {
	if s == "" {
		return "open"
	}
	return s
}

// abuseReports is a page of reports; triage adds what only their
// triagers see.
func (s *Server) abuseReports(ctx context.Context, arg db.ListAbuseReportsParams, cursor string, limit api.LimitParam, triage bool) (api.AbuseReportPage, error) {
	lim := limitOr(limit)
	arg.Lim = int32(lim + 1) // #nosec G115 -- lim is at most 100, the limit parameter's maximum
	if cursor != "" {
		at, id, err := reportCursor(cursor)
		if err != nil {
			return api.AbuseReportPage{}, err
		}
		arg.Before, arg.BeforeID = &at, id
	}
	rows, err := q(ctx).ListAbuseReports(ctx, arg)
	if err != nil {
		return api.AbuseReportPage{}, internalError(err)
	}
	out := api.AbuseReportPage{Items: []api.AbuseReport{}}
	for i, r := range rows {
		if i == lim {
			last := rows[i-1]
			out.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(last.CreatedAt.Format(time.RFC3339Nano) + "|" + last.ID.String()))
			break
		}
		out.Items = append(out.Items, abuseReportRow(r, triage))
	}
	return out, nil
}

func reportCursor(c string) (time.Time, uuid.UUID, error) {
	bad := invalid("cursor", "a cursor from the last page")
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return time.Time{}, uuid.Nil, bad
	}
	at, id, ok := strings.Cut(string(b), "|")
	t, terr := time.Parse(time.RFC3339Nano, at)
	u, uerr := uuid.Parse(id)
	if !ok || terr != nil || uerr != nil {
		return time.Time{}, uuid.Nil, bad
	}
	return t, u, nil
}

func (s *Server) abuseReportAPI(ctx context.Context, id uuid.UUID, triage bool) (api.AbuseReport, error) {
	rows, err := q(ctx).ListAbuseReports(ctx, db.ListAbuseReportsParams{OnlyID: &id, State: "all", Lim: 1})
	if err != nil {
		return api.AbuseReport{}, internalError(err)
	}
	if len(rows) == 0 {
		return api.AbuseReport{}, notFound()
	}
	return abuseReportRow(rows[0], triage), nil
}

func abuseReportRow(r db.ListAbuseReportsRow, triage bool) api.AbuseReport {
	out := api.AbuseReport{Id: r.ID, Category: api.AbuseCategory(r.Category), Details: r.Details, Route: api.AbuseRoute(r.Route),
		State: api.AbuseReportState(r.State), Action: api.AbuseAction(r.Action), CreatedAt: r.CreatedAt}
	out.Target.Kind, out.Target.Label, out.Target.Repo = api.AbuseTargetKind(r.TargetKind), r.TargetLabel, r.RepoName
	out.Target.Number, out.Target.Package = r.IssueNumber, r.Package
	if r.CommentID != nil {
		out.Target.CommentId = *r.CommentID
	}
	if r.TargetKind == "user" {
		out.Target.Login = r.SubjectLogin
	}
	if r.DecidedAt != nil {
		out.DecidedAt = *r.DecidedAt
	}
	if triage {
		out.Reporter, out.Subject, out.Excerpt, out.Note, out.DecidedBy = r.ReporterLogin, r.SubjectLogin, r.Excerpt, r.Note, r.DecidedByLogin
	}
	return out
}

func (s *Server) decideAbuseReport(ctx context.Context, id uuid.UUID, admin bool, b *api.DecideAbuseReport) (api.AbuseReport, error) {
	action := string(b.Action)
	if action == "" {
		action = string(api.ActionNone)
	}
	note := strings.TrimSpace(b.Note)
	// Suspending freezes an account and blocking shuts a person out of an
	// org: each needs a passkey check, by admins and maintainers alike
	// (impersonation-and-abuse.md, the passkey gate).
	if action == string(api.ActionSuspend) || action == string(api.ActionBlock) {
		if err := s.requirePasskey(ctx, "required"); err != nil {
			return api.AbuseReport{}, err
		}
	}
	d, err := q(ctx).DecideAbuseReport(ctx, db.DecideAbuseReportParams{ID: id, AsAdmin: admin, State: string(b.State), Action: action,
		Note: note, At: s.now()})
	switch {
	case store.IsCode(err, "P0002"):
		return api.AbuseReport{}, notFound()
	case store.IsConstraint(err, "abuse_reports_decided"):
		return api.AbuseReport{}, problem(http.StatusConflict, "decided", "The report has been decided.")
	case store.IsConstraint(err, "abuse_action"):
		return api.AbuseReport{}, invalid("action", "an action that fits what was reported: hide a comment, lock a thread, block or suspend a person; none when dismissed")
	case store.IsConstraint(err, "org_blocks_member"):
		return api.AbuseReport{}, problem(http.StatusConflict, "member", "They are a member of the org: freeze them in the org instead of blocking them.")
	case store.IsConstraint(err, "org_blocks_self"):
		return api.AbuseReport{}, problem(http.StatusConflict, "self", "You can't block yourself.")
	case store.IsCode(err, "42501"):
		return api.AbuseReport{}, problem(http.StatusForbidden, "forbidden", "You may not take that action: "+pgMessage(err)+".")
	case err != nil:
		return api.AbuseReport{}, internalError(err)
	}
	out, err := s.abuseReportAPI(ctx, d.ID, true)
	if err != nil {
		return api.AbuseReport{}, err
	}
	st := stateFrom(ctx)
	st.resource = "abuse_report:" + id.String()
	st.detail = map[string]any{"report": id, "state": b.State, "action": action, "label": out.Target.Label}
	if note != "" {
		st.detail["note"] = note
	}
	if out.Subject != "" && action != string(api.ActionNone) {
		st.detail["subject"] = out.Subject
	}
	if action == string(api.ActionSuspend) {
		st.detail["frozen"] = d.Frozen == ""
	}
	return out, nil
}

// pgMessage is a database refusal's message.
func pgMessage(err error) string {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Message
	}
	return "refused"
}

func (s *Server) DecideRepoAbuseReport(ctx context.Context, req api.DecideRepoAbuseReportRequestObject) (api.DecideRepoAbuseReportResponseObject, error) {
	out, err := s.decideAbuseReport(ctx, req.ReportId, false, req.Body)
	if err != nil {
		return nil, err
	}
	return api.DecideRepoAbuseReport200JSONResponse(out), nil
}

func (s *Server) DecideEnterpriseAbuseReport(ctx context.Context, req api.DecideEnterpriseAbuseReportRequestObject) (api.DecideEnterpriseAbuseReportResponseObject, error) {
	out, err := s.decideAbuseReport(ctx, req.ReportId, true, req.Body)
	if err != nil {
		return nil, err
	}
	return api.DecideEnterpriseAbuseReport200JSONResponse(out), nil
}

func (s *Server) EscalateRepoAbuseReport(ctx context.Context, req api.EscalateRepoAbuseReportRequestObject) (api.EscalateRepoAbuseReportResponseObject, error) {
	r, err := q(ctx).EscalateAbuseReport(ctx, db.EscalateAbuseReportParams{ID: req.ReportId, At: s.now()})
	switch {
	case store.IsCode(err, "P0002"):
		return nil, notFound()
	case store.IsConstraint(err, "abuse_reports_decided"):
		return nil, problem(http.StatusConflict, "decided", "The report has been decided.")
	case err != nil:
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "abuse_report:" + r.ID.String()
	st.detail = map[string]any{"report": r.ID, "label": r.TargetLabel}
	// The maintainers no longer read it; whoever escalated it sees it as
	// they would any report of theirs, if at all.
	out := api.AbuseReport{Id: r.ID, Category: api.AbuseCategory(r.Category), Details: r.Details, Route: api.AbuseRoute(r.Route),
		State: api.AbuseReportState(r.State), Action: api.AbuseAction(r.Action), CreatedAt: r.CreatedAt}
	out.Target.Kind, out.Target.Label = api.AbuseTargetKind(r.TargetKind), r.TargetLabel
	return api.EscalateRepoAbuseReport200JSONResponse(out), nil
}

// --- hidden comments ---

func (s *Server) hideComment(ctx context.Context, number int64, id uuid.UUID, reason *string) error {
	sc := s.issueScope(ctx)
	i, err := s.getIssue(ctx, sc, number)
	if err != nil {
		return err
	}
	c, err := s.getComment(ctx, i, id)
	if err != nil {
		return err
	}
	changed, err := q(ctx).HideComment(ctx, db.HideCommentParams{CommentID: c.ID, Reason: reason, At: s.now()})
	if store.IsCode(err, "P0002") {
		return notFound()
	} else if err != nil {
		return internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "repo:" + sc.repo.ID
	st.detail = map[string]any{"number": number, "comment_id": c.ID, "changed": changed}
	if reason != nil {
		st.detail["reason"] = *reason
	}
	return nil
}

func (s *Server) HideIssueComment(ctx context.Context, req api.HideIssueCommentRequestObject) (api.HideIssueCommentResponseObject, error) {
	reason := string(req.Body.Reason)
	if err := s.hideComment(ctx, req.Number, req.CommentId, &reason); err != nil {
		return nil, err
	}
	return api.HideIssueComment204Response{}, nil
}

func (s *Server) UnhideIssueComment(ctx context.Context, req api.UnhideIssueCommentRequestObject) (api.UnhideIssueCommentResponseObject, error) {
	if err := s.hideComment(ctx, req.Number, req.CommentId, nil); err != nil {
		return nil, err
	}
	return api.UnhideIssueComment204Response{}, nil
}

// hiddenOf is which of comments ids are hidden, and how.
func hiddenOf(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]api.CommentHidden, error) {
	rows, err := q(ctx).HiddenComments(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]api.CommentHidden, len(rows))
	for _, r := range rows {
		out[r.CommentID] = api.CommentHidden{Reason: api.HiddenReason(r.Reason), By: r.HiddenByLogin, At: r.HiddenAt}
	}
	return out, nil
}

// --- org blocks ---

func (s *Server) ListOrgBlocks(ctx context.Context, req api.ListOrgBlocksRequestObject) (api.ListOrgBlocksResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).ListOrgBlocks(ctx, oid)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.OrgBlockList{Items: []api.OrgBlock{}}
	for _, r := range rows {
		out.Items = append(out.Items, api.OrgBlock{Login: r.Login, Reason: r.Reason, BlockedBy: r.BlockedByLogin, CreatedAt: r.CreatedAt})
	}
	return api.ListOrgBlocks200JSONResponse(out), nil
}

func (s *Server) orgBlock(ctx context.Context, org, login string, blocking bool, reason string) error {
	oid, err := orgID(ctx, org)
	if err != nil {
		return err
	}
	r, err := q(ctx).OrgBlock(ctx, db.OrgBlockParams{OrgID: oid, Login: login, Blocking: blocking, Reason: strings.TrimSpace(reason), At: s.now()})
	switch {
	case store.IsCode(err, "P0002"):
		return problem(http.StatusNotFound, "not_found", "The enterprise has no such person.")
	case store.IsConstraint(err, "org_blocks_member"):
		return problem(http.StatusConflict, "member", "They are a member of the org: freeze them in the org instead of blocking them.")
	case store.IsConstraint(err, "org_blocks_self"):
		return problem(http.StatusConflict, "self", "You can't block yourself.")
	case store.IsCode(err, "42501"):
		return problem(http.StatusForbidden, "forbidden", "Only the org's owners block people from it.")
	case err != nil:
		return internalError(err)
	}
	st := stateFrom(ctx)
	st.resource, st.orgID = "principal:"+r.PrincipalID.String(), oid
	st.detail = map[string]any{"org": org, "login": login, "changed": r.Result == ""}
	if blocking && reason != "" {
		st.detail["reason"] = strings.TrimSpace(reason)
	}
	return nil
}

func (s *Server) BlockOrgPerson(ctx context.Context, req api.BlockOrgPersonRequestObject) (api.BlockOrgPersonResponseObject, error) {
	reason := ""
	if req.Body != nil {
		reason = req.Body.Reason
	}
	if err := s.orgBlock(ctx, req.Org, req.Login, true, reason); err != nil {
		return nil, err
	}
	return api.BlockOrgPerson204Response{}, nil
}

func (s *Server) UnblockOrgPerson(ctx context.Context, req api.UnblockOrgPersonRequestObject) (api.UnblockOrgPersonResponseObject, error) {
	if err := s.orgBlock(ctx, req.Org, req.Login, false, ""); err != nil {
		return nil, err
	}
	return api.UnblockOrgPerson204Response{}, nil
}

// blockedProblem is a write refused to someone blocked from the org.
func blockedProblem() *Problem {
	return problem(http.StatusForbidden, "blocked", "You are blocked from this organization: you can read what anyone may, but not write here.")
}
