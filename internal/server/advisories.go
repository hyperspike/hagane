package server

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"math/big"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/cvss"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Private vulnerability reports and repository security advisories
// (docs/design/security-advisories.md, 00340). Row policies decide who
// sees each advisory and who may write it; these handlers add what a
// policy can't say kindly (why a write is refused) and the inbox, audit
// and webhook around them.

// advisoriesWrite reads and decides a repo's reports and advisories.
const advisoriesWrite = "repo.advisories.write"

// ghsaAlphabet is GHSA's: no vowels, nothing that reads as another
// character.
const ghsaAlphabet = "23456789cfghjmpqrvwx"

// newGhsaID is HGSA- and three random groups of four.
func newGhsaID() string {
	var b strings.Builder
	b.WriteString("HGSA")
	n := big.NewInt(int64(len(ghsaAlphabet)))
	for i := range 12 {
		if i%4 == 0 {
			b.WriteByte('-')
		}
		x, err := rand.Int(rand.Reader, n)
		if err != nil {
			panic(err) // crypto/rand doesn't fail
		}
		b.WriteByte(ghsaAlphabet[x.Int64()])
	}
	return b.String()
}

func advisoryNotFound(id string) error {
	return problem(http.StatusNotFound, "not_found", "The repository has no security advisory "+id+".")
}

func (s *Server) getAdvisory(ctx context.Context, sc scope, id string) (db.SecurityAdvisory, error) {
	a, err := q(ctx).SecurityAdvisory(ctx, db.SecurityAdvisoryParams{RepoID: sc.rid, GhsaID: id})
	if store.NotFound(err) {
		return a, advisoryNotFound(id)
	}
	if err != nil {
		return a, internalError(err)
	}
	return a, nil
}

// advisoryRole is what the caller is to an advisory.
type advisoryRole struct{ manager, insider bool }

func (s *Server) advisoryRole(ctx context.Context, sc scope, a db.SecurityAdvisory, manager *bool) (advisoryRole, error) {
	var r advisoryRole
	if sc.p == nil {
		return r, nil
	}
	if manager == nil {
		m, err := q(ctx).AdvisoryManager(ctx, sc.rid)
		if err != nil {
			return r, internalError(err)
		}
		manager = &m
	}
	r.manager = *manager
	if r.manager {
		r.insider = true
		return r, nil
	}
	in, err := q(ctx).AdvisoryInsider(ctx, db.AdvisoryInsiderParams{RepoID: sc.rid, ID: a.ID, Author: a.AuthorID})
	if err != nil {
		return r, internalError(err)
	}
	r.insider = in
	return r, nil
}

// canEdit: managers edit any; insiders a report's or a draft's text.
func (r advisoryRole) canEdit(state string) bool {
	return r.manager || (r.insider && (state == "triage" || state == "draft"))
}

func numericScore(n pgtype.Numeric) (float64, bool) {
	if !n.Valid {
		return 0, false
	}
	f, err := n.Float64Value()
	if err != nil || !f.Valid {
		return 0, false
	}
	return f.Float64, true
}

func scoreNumeric(score float64) pgtype.Numeric {
	return pgtype.Numeric{Int: big.NewInt(int64(score*10 + 0.5)), Exp: -1, Valid: true}
}

func (s *Server) advisoryURL(sc scope, id string) string {
	return s.baseURL + "/" + sc.repo.Owner + "/" + sc.repo.Name + "/security/advisories/" + id
}

// advisoryAPI is a as the caller may see it: its author and collaborators
// only for its insiders.
func (s *Server) advisoryAPI(ctx context.Context, sc scope, a db.SecurityAdvisory, role advisoryRole) (api.SecurityAdvisory, error) {
	out := api.SecurityAdvisory{GhsaId: a.GhsaID, State: api.AdvisoryState(a.State), Summary: a.Summary, Description: a.Description,
		CweIds: a.CweIds, Reported: a.Reported, CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt, HtmlUrl: s.advisoryURL(sc, a.GhsaID),
		ViewerCanManage: role.manager, ViewerCanEdit: role.canEdit(a.State) && !sc.repo.Archived, Vulnerabilities: []api.AdvisoryVulnerability{}}
	if out.CweIds == nil {
		out.CweIds = []string{}
	}
	if a.Severity != nil {
		out.Severity = api.AdvisorySeverity(*a.Severity)
	}
	if score, ok := numericScore(a.CvssScore); ok && a.CvssVector != nil {
		out.Cvss = api.AdvisoryCVSS{VectorString: *a.CvssVector, Score: score}
	}
	if err := json.Unmarshal(a.Vulnerabilities, &out.Vulnerabilities); err != nil {
		return out, internalError(err)
	}
	for _, t := range []struct {
		at  *time.Time
		out *time.Time
	}{{a.AcceptedAt, &out.AcceptedAt}, {a.PublishedAt, &out.PublishedAt}, {a.ClosedAt, &out.ClosedAt}} {
		if t.at != nil {
			*t.out = *t.at
		}
	}
	ids := idSet{}
	ids.add(a.PublishedBy)
	var collaborators []db.SecurityAdvisoryCollaboratorsRow
	if role.insider {
		ids.add(a.AuthorID)
		var err error
		if collaborators, err = q(ctx).SecurityAdvisoryCollaborators(ctx, a.ID); err != nil {
			return out, internalError(err)
		}
		for _, c := range collaborators {
			ids.add(&c.PrincipalID)
		}
	}
	who, err := refs(ctx, ids.list())
	if err != nil {
		return out, internalError(err)
	}
	if a.PublishedBy != nil {
		out.Publisher = refOf(who, a.PublishedBy)
	}
	if role.insider {
		if a.AuthorID != nil {
			out.Author = refOf(who, a.AuthorID)
		}
		out.Collaborators = []api.PrincipalRef{}
		for _, c := range collaborators {
			out.Collaborators = append(out.Collaborators, refOf(who, &c.PrincipalID))
		}
	}
	return out, nil
}

// advisoryFields are an advisory's checked fields, as stored.
type advisoryFields struct {
	summary, description string
	severity, vector     *string
	score                pgtype.Numeric
	cwes                 []string
	vulnerabilities      []byte
}

// setSeverity takes a severity and a CVSS vector, either "" for none: the
// vector's score and severity, with which a severity given must agree.
func (f *advisoryFields) setSeverity(severity, vector string) error {
	f.severity, f.vector, f.score = nil, nil, pgtype.Numeric{}
	if vector = strings.TrimSpace(vector); vector != "" {
		score, sev, err := cvss.Score(vector)
		if err != nil {
			return invalid("cvss_vector_string", "A CVSS 3.0 or 3.1 base vector, such as CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H.")
		}
		if severity != "" && severity != sev {
			return invalid("severity", "The vector's severity is "+noSeverity(sev)+": leave severity out, or give that.")
		}
		f.vector, f.score = &vector, scoreNumeric(score)
		severity = sev
	}
	if severity != "" {
		if !api.AdvisorySeverity(severity).Valid() {
			return invalid("severity", "critical, high, medium or low.")
		}
		f.severity = &severity
	}
	return nil
}

func noSeverity(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func (f *advisoryFields) setCWEs(ids []string) error {
	f.cwes = []string{}
	for _, id := range ids {
		id = strings.ToUpper(strings.TrimSpace(id))
		if !cwePattern(id) {
			return invalid("cwe_ids", "CWE ids are CWE- and a number, such as CWE-79.")
		}
		if !slices.Contains(f.cwes, id) {
			f.cwes = append(f.cwes, id)
		}
	}
	if len(f.cwes) > 20 {
		return invalid("cwe_ids", "At most 20.")
	}
	return nil
}

func cwePattern(id string) bool {
	n, ok := strings.CutPrefix(id, "CWE-")
	if !ok || n == "" || len(n) > 5 {
		return false
	}
	_, err := strconv.ParseUint(n, 10, 32)
	return err == nil && !strings.HasPrefix(n, "+")
}

func (f *advisoryFields) setVulnerabilities(vs []api.AdvisoryVulnerability) error {
	if len(vs) > 50 {
		return invalid("vulnerabilities", "At most 50 packages.")
	}
	out := make([]api.AdvisoryVulnerability, 0, len(vs))
	for _, v := range vs {
		v.Package.Name = strings.TrimSpace(v.Package.Name)
		if !v.Package.Ecosystem.Valid() {
			return invalid("vulnerabilities", "A package's ecosystem is one of actions, composer, erlang, go, maven, npm, nuget, other, pip, pub, rubygems, rust or swift.")
		}
		if v.Package.Name == "" || len(v.Package.Name) > 1024 || strings.ContainsAny(v.Package.Name, "\x00\n\r\t") {
			return invalid("vulnerabilities", "Each package needs a name.")
		}
		v.VulnerableVersionRange = strings.TrimSpace(v.VulnerableVersionRange)
		if _, _, err := versionRange(v.VulnerableVersionRange); err != nil {
			return invalid("vulnerabilities", err.Error())
		}
		v.PatchedVersions = strings.TrimSpace(v.PatchedVersions)
		out = append(out, v)
	}
	b, err := json.Marshal(out)
	if err != nil {
		return internalError(err)
	}
	f.vulnerabilities = b
	return nil
}

func newAdvisoryFields(b api.CreateSecurityAdvisory) (advisoryFields, error) {
	f := advisoryFields{summary: strings.TrimSpace(b.Summary), description: b.Description}
	if f.summary == "" || strings.ContainsAny(f.summary, "\n\r\t\x00") {
		return f, invalid("summary", "One line.")
	}
	if err := f.setSeverity(string(b.Severity), b.CvssVectorString); err != nil {
		return f, err
	}
	if err := f.setCWEs(b.CweIds); err != nil {
		return f, err
	}
	return f, f.setVulnerabilities(b.Vulnerabilities)
}

// insertAdvisory makes a draft (reported false) or a report.
func (s *Server) insertAdvisory(ctx context.Context, sc scope, b api.CreateSecurityAdvisory, reported bool) (db.SecurityAdvisory, error) {
	f, err := newAdvisoryFields(b)
	if err != nil {
		return db.SecurityAdvisory{}, err
	}
	state := "draft"
	if reported {
		state = "triage"
	}
	arg := db.InsertSecurityAdvisoryParams{EnterpriseID: uuid.MustParse(sc.repo.Enterprise), RepoID: sc.rid, State: state, Reported: reported,
		Summary: f.summary, Description: f.description, Severity: f.severity, CvssVector: f.vector, CvssScore: f.score, CweIds: f.cwes,
		Vulnerabilities: f.vulnerabilities, AuthorID: uuidPtr(sc.p.ID), At: s.now()}
	for range 3 {
		arg.GhsaID = newGhsaID()
		a, err := q(ctx).InsertSecurityAdvisory(ctx, arg)
		if store.IsConstraint(err, "security_advisories_ghsa_id_key") {
			continue // one in 20^12: try another
		}
		return a, err
	}
	return db.SecurityAdvisory{}, internalError(nil)
}

// advisoryAudited records which advisory a write was about, never its
// summary or text: the audit log's readers aren't the advisory's.
func advisoryAudited(ctx context.Context, a db.SecurityAdvisory, detail map[string]any) {
	st := stateFrom(ctx)
	st.resource = "security_advisory:" + a.ID.String()
	if detail == nil {
		detail = map[string]any{}
	}
	detail["ghsa_id"], detail["state"] = a.GhsaID, a.State
	st.detail = detail
}

func (s *Server) notifyAdvisory(ctx context.Context, a db.SecurityAdvisory, event string) error {
	if _, err := q(ctx).AdvisoryNotify(ctx, db.AdvisoryNotifyParams{ID: a.ID, Event: event, At: s.now()}); err != nil {
		return internalError(err)
	}
	return nil
}

func (s *Server) ListSecurityAdvisories(ctx context.Context, req api.ListSecurityAdvisoriesRequestObject) (api.ListSecurityAdvisoriesResponseObject, error) {
	sc := s.issueScope(ctx)
	lim := limitOr(req.Params.Limit)
	states := []string{"triage", "draft", "published", "closed"}
	if st := string(req.Params.State); st != "" {
		if !slices.Contains(states, st) {
			return nil, invalid("state", "triage, draft, published or closed")
		}
		states = []string{st}
	}
	arg := db.ListSecurityAdvisoriesParams{RepoID: sc.rid, States: states, Lim: int32(lim + 1)}
	if req.Params.Cursor != "" {
		at, id, err := decodeNotificationCursor(string(req.Params.Cursor))
		if err != nil {
			return nil, err
		}
		arg.BeforeAt, arg.BeforeID = &at, &id
	}
	rows, err := q(ctx).ListSecurityAdvisories(ctx, arg)
	if err != nil {
		return nil, internalError(err)
	}
	page := api.SecurityAdvisoryPage{Items: []api.SecurityAdvisory{}}
	if len(rows) > lim {
		rows = rows[:lim]
		last := rows[lim-1]
		page.NextCursor = encodeCursor(strconv.FormatInt(last.CreatedAt.UnixMicro(), 10) + "|" + last.ID.String())
	}
	var manager *bool
	if sc.p != nil {
		m, err := q(ctx).AdvisoryManager(ctx, sc.rid)
		if err != nil {
			return nil, internalError(err)
		}
		manager = &m
	}
	for _, a := range rows {
		role, err := s.advisoryRole(ctx, sc, a, manager)
		if err != nil {
			return nil, err
		}
		out, err := s.advisoryAPI(ctx, sc, a, role)
		if err != nil {
			return nil, err
		}
		page.Items = append(page.Items, out)
	}
	return api.ListSecurityAdvisories200JSONResponse(page), nil
}

// manages refuses a caller who doesn't manage the repo's advisories. The
// operation's x-permission has checked the permission; an agent never
// does.
func (s *Server) manages(ctx context.Context, sc scope) error {
	m, err := q(ctx).AdvisoryManager(ctx, sc.rid)
	if err != nil {
		return internalError(err)
	}
	if !m {
		return problem(http.StatusForbidden, "forbidden", "Managing security advisories needs "+advisoriesWrite+", and isn't for agents.")
	}
	return nil
}

func (s *Server) CreateSecurityAdvisory(ctx context.Context, req api.CreateSecurityAdvisoryRequestObject) (api.CreateSecurityAdvisoryResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	if err := s.manages(ctx, sc); err != nil {
		return nil, err
	}
	a, err := s.insertAdvisory(ctx, sc, *req.Body, false)
	if err != nil {
		return nil, asProblem(err)
	}
	advisoryAudited(ctx, a, nil)
	out, err := s.advisoryAPI(ctx, sc, a, advisoryRole{manager: true, insider: true})
	if err != nil {
		return nil, err
	}
	return api.CreateSecurityAdvisory201JSONResponse(out), nil
}

// asProblem passes a problem through, and makes anything else an
// internal error.
func asProblem(err error) error {
	if _, ok := err.(*Problem); ok {
		return err
	}
	return internalError(err)
}

func (s *Server) ReportSecurityVulnerability(ctx context.Context, req api.ReportSecurityVulnerabilityRequestObject) (api.ReportSecurityVulnerabilityResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	if sc.p.Kind == "agent" {
		return nil, problem(http.StatusForbidden, "forbidden", "Agents don't report vulnerabilities privately.")
	}
	on, err := q(ctx).PrivateVulnerabilityReporting(ctx, sc.rid)
	if err != nil {
		return nil, internalError(err)
	}
	if !on {
		return nil, problem(http.StatusConflict, "reporting_disabled", "The repository doesn't take private vulnerability reports.")
	}
	a, err := s.insertAdvisory(ctx, sc, *req.Body, true)
	if store.IsCode(err, "42501") {
		// Row security: the report couldn't be read back, so the token
		// is narrowed without repo:advisories.
		return nil, problem(http.StatusForbidden, "insufficient_scope",
			"Your token lacks repo.advisories.write, which reading your own report back takes; repo:advisories grants it.")
	}
	if err != nil {
		return nil, asProblem(err)
	}
	if err := s.notifyAdvisory(ctx, a, "advisory.reported"); err != nil {
		return nil, err
	}
	advisoryAudited(ctx, a, nil)
	role, err := s.advisoryRole(ctx, sc, a, nil)
	if err != nil {
		return nil, err
	}
	out, err := s.advisoryAPI(ctx, sc, a, role)
	if err != nil {
		return nil, err
	}
	return api.ReportSecurityVulnerability201JSONResponse(out), nil
}

func (s *Server) GetSecurityAdvisory(ctx context.Context, req api.GetSecurityAdvisoryRequestObject) (api.GetSecurityAdvisoryResponseObject, error) {
	sc := s.issueScope(ctx)
	a, err := s.getAdvisory(ctx, sc, req.GhsaId)
	if err != nil {
		return nil, err
	}
	role, err := s.advisoryRole(ctx, sc, a, nil)
	if err != nil {
		return nil, err
	}
	out, err := s.advisoryAPI(ctx, sc, a, role)
	if err != nil {
		return nil, err
	}
	return api.GetSecurityAdvisory200JSONResponse(out), nil
}

// advisoryMoves are the states each may go to (the guard, 00340, checks
// them again).
var advisoryMoves = map[string][]string{"triage": {"draft", "closed"}, "draft": {"published", "closed"}, "closed": {"draft", "triage"}}

// moveEvent is the inbox's event for a move.
func moveEvent(from, to string) string {
	switch {
	case from == "triage" && to == "draft":
		return "advisory.accepted"
	case to == "published":
		return "advisory.published"
	case to == "closed":
		return "advisory.closed"
	}
	return "advisory.reopened"
}

func (s *Server) UpdateSecurityAdvisory(ctx context.Context, req api.UpdateSecurityAdvisoryRequestObject) (api.UpdateSecurityAdvisoryResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	a, err := s.getAdvisory(ctx, sc, req.GhsaId)
	if err != nil {
		return nil, err
	}
	role, err := s.advisoryRole(ctx, sc, a, nil)
	if err != nil {
		return nil, err
	}
	b := req.Body
	f := advisoryFields{summary: a.Summary, description: a.Description, severity: a.Severity, vector: a.CvssVector, score: a.CvssScore,
		cwes: a.CweIds, vulnerabilities: a.Vulnerabilities}
	var changed []string
	if b.Summary != nil {
		if f.summary = strings.TrimSpace(*b.Summary); f.summary == "" || strings.ContainsAny(f.summary, "\n\r\t\x00") {
			return nil, invalid("summary", "One line.")
		}
		changed = append(changed, "summary")
	}
	if b.Description != nil {
		f.description = *b.Description
		changed = append(changed, "description")
	}
	if b.Severity != nil || b.CvssVectorString != nil {
		// What isn't given stays, and must agree with what is; a vector
		// cleared leaves its severity, unless that is given too.
		vec, sev := "", ""
		if b.CvssVectorString != nil {
			vec = *b.CvssVectorString
		} else if a.CvssVector != nil {
			vec = *a.CvssVector
		}
		if b.Severity != nil {
			sev = string(*b.Severity)
		} else if strings.TrimSpace(vec) == "" && a.Severity != nil {
			sev = *a.Severity
		}
		if err := f.setSeverity(sev, vec); err != nil {
			return nil, err
		}
		changed = append(changed, "severity")
	}
	if b.CweIds != nil {
		if err := f.setCWEs(*b.CweIds); err != nil {
			return nil, err
		}
		changed = append(changed, "cwe_ids")
	}
	if b.Vulnerabilities != nil {
		if err := f.setVulnerabilities(*b.Vulnerabilities); err != nil {
			return nil, err
		}
		changed = append(changed, "vulnerabilities")
	}
	state := a.State
	if b.State != nil && string(*b.State) != a.State {
		state = string(*b.State)
		if !role.manager {
			return nil, problem(http.StatusForbidden, "forbidden", "Accepting, publishing and closing an advisory needs "+advisoriesWrite+".")
		}
		if !slices.Contains(advisoryMoves[a.State], state) || (a.State == "closed" && state == "triage" && (!a.Reported || a.AcceptedAt != nil)) {
			return nil, problem(http.StatusConflict, "invalid_state", "An advisory doesn't go from "+a.State+" to "+state+".")
		}
	}
	if len(changed) > 0 && !role.canEdit(a.State) {
		if role.insider {
			return nil, problem(http.StatusForbidden, "forbidden", "Only those who hold "+advisoriesWrite+" edit a "+a.State+" advisory.")
		}
		return nil, problem(http.StatusForbidden, "forbidden", "Editing an advisory needs "+advisoriesWrite+", or being its author or a collaborator.")
	}
	if len(changed) == 0 && state == a.State {
		out, err := s.advisoryAPI(ctx, sc, a, role)
		if err != nil {
			return nil, err
		}
		return api.UpdateSecurityAdvisory200JSONResponse(out), nil
	}
	if state == "published" && len(f.summary) == 0 {
		return nil, invalid("summary", "A published advisory needs a summary.")
	}
	n, err := q(ctx).UpdateSecurityAdvisory(ctx, db.UpdateSecurityAdvisoryParams{ID: a.ID, State: state, Summary: f.summary, Description: f.description,
		Severity: f.severity, CvssVector: f.vector, CvssScore: f.score, CweIds: f.cwes, Vulnerabilities: f.vulnerabilities, At: s.now()})
	switch {
	case store.IsConstraint(err, "security_advisories_state"):
		return nil, problem(http.StatusConflict, "invalid_state", "An advisory doesn't go from "+a.State+" to "+state+".")
	case store.IsCode(err, "42501"), store.NotFound(err):
		return nil, problem(http.StatusForbidden, "forbidden", "You may not change this advisory.")
	case err != nil:
		return nil, internalError(err)
	}
	detail := map[string]any{"changed": changed}
	if state != a.State {
		detail["from"] = a.State
		if err := s.notifyAdvisory(ctx, n, moveEvent(a.State, state)); err != nil {
			return nil, err
		}
	}
	advisoryAudited(ctx, n, detail)
	out, err := s.advisoryAPI(ctx, sc, n, role)
	if err != nil {
		return nil, err
	}
	if state == "published" && a.State != "published" {
		// What everyone who sees the repo may now read: no insiders' fields.
		pub, err := s.advisoryAPI(ctx, sc, n, advisoryRole{})
		if err != nil {
			return nil, err
		}
		pub.Description = clip(pub.Description, eventBody)
		emit(ctx, "repository_advisory.published", "repo.metadata.read", map[string]any{"advisory": pub})
	}
	return api.UpdateSecurityAdvisory200JSONResponse(out), nil
}

func (s *Server) GetSecurityAdvisoryOSV(ctx context.Context, req api.GetSecurityAdvisoryOSVRequestObject) (api.GetSecurityAdvisoryOSVResponseObject, error) {
	sc := s.issueScope(ctx)
	a, err := s.getAdvisory(ctx, sc, req.GhsaId)
	if err != nil {
		return nil, err
	}
	rec, err := osvRecord(a, s.advisoryURL(sc, a.GhsaID))
	if err != nil {
		return nil, internalError(err)
	}
	return api.GetSecurityAdvisoryOSV200JSONResponse(rec), nil
}

// insiderAdvisory is the advisory, for one of its insiders only: to
// anyone else its conversation doesn't exist.
func (s *Server) insiderAdvisory(ctx context.Context, sc scope, id string) (db.SecurityAdvisory, advisoryRole, error) {
	a, err := s.getAdvisory(ctx, sc, id)
	if err != nil {
		return a, advisoryRole{}, err
	}
	role, err := s.advisoryRole(ctx, sc, a, nil)
	if err != nil {
		return a, role, err
	}
	if !role.insider {
		return a, role, advisoryNotFound(id)
	}
	return a, role, nil
}

func advisoryCommentAPI(c db.SecurityAdvisoryComment, who map[uuid.UUID]api.PrincipalRef) api.SecurityAdvisoryComment {
	return api.SecurityAdvisoryComment{Id: c.ID, Author: refOf(who, c.AuthorID), Body: c.Body, CreatedAt: c.CreatedAt}
}

func (s *Server) ListSecurityAdvisoryComments(ctx context.Context, req api.ListSecurityAdvisoryCommentsRequestObject) (api.ListSecurityAdvisoryCommentsResponseObject, error) {
	sc := s.issueScope(ctx)
	a, _, err := s.insiderAdvisory(ctx, sc, req.GhsaId)
	if err != nil {
		return nil, err
	}
	cs, err := q(ctx).SecurityAdvisoryComments(ctx, a.ID)
	if err != nil {
		return nil, internalError(err)
	}
	ids := idSet{}
	for _, c := range cs {
		ids.add(c.AuthorID)
	}
	who, err := refs(ctx, ids.list())
	if err != nil {
		return nil, internalError(err)
	}
	out := api.SecurityAdvisoryCommentList{Items: make([]api.SecurityAdvisoryComment, 0, len(cs))}
	for _, c := range cs {
		out.Items = append(out.Items, advisoryCommentAPI(c, who))
	}
	return api.ListSecurityAdvisoryComments200JSONResponse(out), nil
}

func (s *Server) CreateSecurityAdvisoryComment(ctx context.Context, req api.CreateSecurityAdvisoryCommentRequestObject) (api.CreateSecurityAdvisoryCommentResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	a, _, err := s.insiderAdvisory(ctx, sc, req.GhsaId)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.Body.Body) == "" {
		return nil, invalid("body", "Write something.")
	}
	c, err := q(ctx).InsertSecurityAdvisoryComment(ctx, db.InsertSecurityAdvisoryCommentParams{AdvisoryID: a.ID, Body: req.Body.Body, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if err := s.notifyAdvisory(ctx, a, "advisory.commented"); err != nil {
		return nil, err
	}
	advisoryAudited(ctx, a, map[string]any{"comment": c.ID})
	who, err := refs(ctx, []uuid.UUID{*c.AuthorID})
	if err != nil {
		return nil, internalError(err)
	}
	return api.CreateSecurityAdvisoryComment201JSONResponse(advisoryCommentAPI(c, who)), nil
}

func (s *Server) collaboratorOf(ctx context.Context, sc scope, ghsa, login string) (db.SecurityAdvisory, uuid.UUID, error) {
	if err := sc.writable(); err != nil {
		return db.SecurityAdvisory{}, uuid.Nil, err
	}
	if err := s.manages(ctx, sc); err != nil {
		return db.SecurityAdvisory{}, uuid.Nil, err
	}
	a, err := s.getAdvisory(ctx, sc, ghsa)
	if err != nil {
		return a, uuid.Nil, err
	}
	id, err := q(ctx).PrincipalByLogin(ctx, login)
	if store.NotFound(err) {
		return a, id, problem(http.StatusNotFound, "not_found", "There's nobody called "+login+" here.")
	}
	if err != nil {
		return a, id, internalError(err)
	}
	return a, id, nil
}

func (s *Server) advisoryAsManager(ctx context.Context, sc scope, a db.SecurityAdvisory) (api.SecurityAdvisory, error) {
	a, err := s.getAdvisory(ctx, sc, a.GhsaID)
	if err != nil {
		return api.SecurityAdvisory{}, err
	}
	return s.advisoryAPI(ctx, sc, a, advisoryRole{manager: true, insider: true})
}

func (s *Server) AddSecurityAdvisoryCollaborator(ctx context.Context, req api.AddSecurityAdvisoryCollaboratorRequestObject) (api.AddSecurityAdvisoryCollaboratorResponseObject, error) {
	sc := s.issueScope(ctx)
	a, id, err := s.collaboratorOf(ctx, sc, req.GhsaId, req.Login)
	if err != nil {
		return nil, err
	}
	if a.State == "published" {
		return nil, problem(http.StatusConflict, "published", "A published advisory takes no more collaborators: everyone who sees the repository reads it.")
	}
	n, err := q(ctx).AddSecurityAdvisoryCollaborator(ctx, db.AddSecurityAdvisoryCollaboratorParams{AdvisoryID: a.ID, PrincipalID: id, At: s.now()})
	if store.IsCode(err, "42501") {
		return nil, problem(http.StatusBadRequest, "invalid_request", req.Login+" can't be a collaborator: a collaborator is a person who already sees the repository.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	if n > 0 {
		if err := s.notifyAdvisory(ctx, a, "advisory.collaborator_added"); err != nil {
			return nil, err
		}
	}
	advisoryAudited(ctx, a, map[string]any{"collaborator": id})
	out, err := s.advisoryAsManager(ctx, sc, a)
	if err != nil {
		return nil, err
	}
	return api.AddSecurityAdvisoryCollaborator200JSONResponse(out), nil
}

func (s *Server) RemoveSecurityAdvisoryCollaborator(ctx context.Context, req api.RemoveSecurityAdvisoryCollaboratorRequestObject) (api.RemoveSecurityAdvisoryCollaboratorResponseObject, error) {
	sc := s.issueScope(ctx)
	a, id, err := s.collaboratorOf(ctx, sc, req.GhsaId, req.Login)
	if err != nil {
		return nil, err
	}
	n, err := q(ctx).RemoveSecurityAdvisoryCollaborator(ctx, db.RemoveSecurityAdvisoryCollaboratorParams{AdvisoryID: a.ID, PrincipalID: id})
	if err != nil {
		return nil, internalError(err)
	}
	if n == 0 {
		return nil, problem(http.StatusNotFound, "not_found", req.Login+" isn't a collaborator on "+a.GhsaID+".")
	}
	advisoryAudited(ctx, a, map[string]any{"collaborator": id})
	out, err := s.advisoryAsManager(ctx, sc, a)
	if err != nil {
		return nil, err
	}
	return api.RemoveSecurityAdvisoryCollaborator200JSONResponse(out), nil
}

func (s *Server) GetPrivateVulnerabilityReporting(ctx context.Context, _ api.GetPrivateVulnerabilityReportingRequestObject) (api.GetPrivateVulnerabilityReportingResponseObject, error) {
	sc := s.issueScope(ctx)
	on, err := q(ctx).PrivateVulnerabilityReporting(ctx, sc.rid)
	if err != nil {
		return nil, internalError(err)
	}
	return api.GetPrivateVulnerabilityReporting200JSONResponse{Enabled: on}, nil
}

func (s *Server) setReporting(ctx context.Context, on bool) (api.PrivateVulnerabilityReporting, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return api.PrivateVulnerabilityReporting{}, err
	}
	if err := s.manages(ctx, sc); err != nil {
		return api.PrivateVulnerabilityReporting{}, err
	}
	if err := q(ctx).SetPrivateVulnerabilityReporting(ctx, db.SetPrivateVulnerabilityReportingParams{ID: sc.rid, Enabled: on}); err != nil {
		return api.PrivateVulnerabilityReporting{}, internalError(err)
	}
	stateFrom(ctx).resource = "repo:" + sc.repo.ID
	return api.PrivateVulnerabilityReporting{Enabled: on}, nil
}

func (s *Server) EnablePrivateVulnerabilityReporting(ctx context.Context, _ api.EnablePrivateVulnerabilityReportingRequestObject) (api.EnablePrivateVulnerabilityReportingResponseObject, error) {
	out, err := s.setReporting(ctx, true)
	if err != nil {
		return nil, err
	}
	return api.EnablePrivateVulnerabilityReporting200JSONResponse(out), nil
}

func (s *Server) DisablePrivateVulnerabilityReporting(ctx context.Context, _ api.DisablePrivateVulnerabilityReportingRequestObject) (api.DisablePrivateVulnerabilityReportingResponseObject, error) {
	out, err := s.setReporting(ctx, false)
	if err != nil {
		return nil, err
	}
	return api.DisablePrivateVulnerabilityReporting200JSONResponse(out), nil
}
