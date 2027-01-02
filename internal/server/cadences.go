package server

import (
	"context"
	"crypto/md5" // #nosec G501 -- md5 as hagane_cadence_iteration_id has it, for ids, not security
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// An org's iteration cadences (docs/design/everyday.md, D10, 00272):
// numbered iterations from a start date, which a project's iteration
// field may follow. The iterations themselves live in the fields that
// follow (00272's triggers write them); here they are worked out again
// from the cadence, the same way, to sum the time spent in each.

// cadenceIterationID is hagane_cadence_iteration_id: md5 of the
// cadence and the number, as a uuid.
func cadenceIterationID(cid uuid.UUID, n int) uuid.UUID {
	return uuid.UUID(md5.Sum([]byte("cadence:" + cid.String() + ":" + strconv.Itoa(n)))) // #nosec G401 -- the same md5 as hagane_cadence_iteration_id in SQL, so the ids match
}

// cadenceCurrent is the current iteration's number, 0 before the start.
func cadenceCurrent(c db.OrgCadence, today time.Time) int {
	start := c.StartDate.Time
	if today.Before(start) {
		return 0
	}
	return int(today.Sub(start).Hours()/24)/(int(c.Weeks)*7) + 1
}

func cadenceAPI(c db.OrgCadence, today time.Time) api.Cadence {
	return api.Cadence{Id: c.ID, Title: c.Title, StartDate: openapi_types.Date{Time: c.StartDate.Time}, Weeks: int(c.Weeks),
		Ahead: int(c.Ahead), Current: cadenceCurrent(c, today), CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt}
}

// cadenceIterations are those hagane_cadence_config makes, newest first.
func cadenceIterations(c db.OrgCadence, today time.Time, sums map[uuid.UUID]db.CadenceTimeRow) []api.CadenceIteration {
	cur, days := cadenceCurrent(c, today), int(c.Weeks)*7
	out := []api.CadenceIteration{}
	for n := cur + int(c.Ahead); n >= max(1, cur+int(c.Ahead)-99); n-- {
		start := c.StartDate.Time.AddDate(0, 0, (n-1)*days)
		id := cadenceIterationID(c.ID, n)
		sum := sums[id]
		out = append(out, api.CadenceIteration{Id: id, Number: n, Title: c.Title + " " + strconv.Itoa(n),
			StartDate: openapi_types.Date{Time: start}, EndDate: openapi_types.Date{Time: start.AddDate(0, 0, days-1)},
			Issues: int(sum.Issues), EstimateMinutes: sum.Estimate, SpentMinutes: sum.Spent})
	}
	return out
}

func cadenceTaken(title string) error {
	return problem(http.StatusConflict, "cadence_exists", "The org has a cadence called "+title+".")
}

func cadenceOf(ctx context.Context, oid, id uuid.UUID) (db.OrgCadence, error) {
	c, err := q(ctx).OrgCadence(ctx, db.OrgCadenceParams{OrgID: oid, ID: id})
	if store.NotFound(err) {
		return c, problem(http.StatusNotFound, "not_found", "The org has no such cadence.")
	}
	if err != nil {
		return c, internalError(err)
	}
	return c, nil
}

func (s *Server) ListOrgCadences(ctx context.Context, req api.ListOrgCadencesRequestObject) (api.ListOrgCadencesResponseObject, error) {
	oid, err := planningOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	cs, err := q(ctx).OrgCadences(ctx, oid)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.CadenceList{Items: []api.Cadence{}}
	for _, c := range cs {
		out.Items = append(out.Items, cadenceAPI(c, s.today()))
	}
	return api.ListOrgCadences200JSONResponse(out), nil
}

func (s *Server) GetOrgCadence(ctx context.Context, req api.GetOrgCadenceRequestObject) (api.GetOrgCadenceResponseObject, error) {
	oid, err := planningOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	c, err := cadenceOf(ctx, oid, req.Id)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).CadenceTime(ctx, &c.ID)
	if err != nil {
		return nil, internalError(err)
	}
	sums := map[uuid.UUID]db.CadenceTimeRow{}
	for _, r := range rows {
		sums[r.IterationID] = r
	}
	out := cadenceAPI(c, s.today())
	out.Iterations = cadenceIterations(c, s.today(), sums)
	return api.GetOrgCadence200JSONResponse(out), nil
}

func (s *Server) CreateOrgCadence(ctx context.Context, req api.CreateOrgCadenceRequestObject) (api.CreateOrgCadenceResponseObject, error) {
	oid, err := planningOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	b := req.Body
	title := strings.TrimSpace(b.Title)
	if title == "" {
		return nil, invalid("title", "blank")
	}
	ahead := 3
	if b.Ahead != 0 {
		ahead = b.Ahead
	}
	c, err := q(ctx).CreateOrgCadence(ctx, db.CreateOrgCadenceParams{OrgID: oid, Title: title, StartDate: pgtype.Date{Time: b.StartDate.Time, Valid: true},
		Weeks: int32(b.Weeks), Ahead: int32(ahead), At: s.now()}) // #nosec G115 -- weeks is 1 to 8 and ahead 1 to 12, the spec's bounds
	switch {
	case store.IsUniqueViolation(err, "org_cadences_org_id_title_key"):
		return nil, cadenceTaken(title)
	case err != nil:
		return nil, internalError(err)
	}
	planningAudited(ctx, oid, "cadence:"+c.ID.String(), c.Title)
	return api.CreateOrgCadence201JSONResponse(cadenceAPI(c, s.today())), nil
}

func (s *Server) UpdateOrgCadence(ctx context.Context, req api.UpdateOrgCadenceRequestObject) (api.UpdateOrgCadenceResponseObject, error) {
	oid, err := planningOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	c, err := cadenceOf(ctx, oid, req.Id)
	if err != nil {
		return nil, err
	}
	b := req.Body
	p := db.UpdateOrgCadenceParams{OrgID: oid, ID: c.ID, Title: c.Title, StartDate: c.StartDate, Weeks: c.Weeks, Ahead: c.Ahead, At: s.now()}
	if b.Title != nil {
		if p.Title = strings.TrimSpace(*b.Title); p.Title == "" {
			return nil, invalid("title", "blank")
		}
	}
	if b.StartDate != nil {
		p.StartDate = pgtype.Date{Time: b.StartDate.Time, Valid: true}
	}
	if b.Weeks != nil {
		p.Weeks = int32(*b.Weeks) // #nosec G115 -- weeks is 1 to 8, the spec's bounds
	}
	if b.Ahead != nil {
		p.Ahead = int32(*b.Ahead) // #nosec G115 -- ahead is 1 to 12, the spec's bounds
	}
	c, err = q(ctx).UpdateOrgCadence(ctx, p)
	switch {
	case store.IsUniqueViolation(err, "org_cadences_org_id_title_key"):
		return nil, cadenceTaken(p.Title)
	case err != nil:
		return nil, internalError(err)
	}
	if err := s.syncCadence(ctx, c.ID); err != nil {
		return nil, err
	}
	planningAudited(ctx, oid, "cadence:"+c.ID.String(), c.Title)
	return api.UpdateOrgCadence200JSONResponse(cadenceAPI(c, s.today())), nil
}

func (s *Server) DeleteOrgCadence(ctx context.Context, req api.DeleteOrgCadenceRequestObject) (api.DeleteOrgCadenceResponseObject, error) {
	oid, err := planningOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	c, err := cadenceOf(ctx, oid, req.Id)
	if err != nil {
		return nil, err
	}
	if _, err := q(ctx).DeleteOrgCadence(ctx, db.DeleteOrgCadenceParams{OrgID: oid, ID: c.ID}); err != nil {
		return nil, internalError(err)
	}
	planningAudited(ctx, oid, "cadence:"+c.ID.String(), c.Title)
	return api.DeleteOrgCadence204Response{}, nil
}

// AdvanceCadences brings every following field up to today's iterations:
// run with the project workers, hourly.
func (s *Server) AdvanceCadences(ctx context.Context) error {
	return s.serviceTx(ctx, func(qs *db.Queries) error {
		_, err := qs.AdvanceCadences(ctx, pgtype.Date{Time: s.today(), Valid: true})
		return err
	})
}

// syncCadence gives the fields that follow the cadence its iterations as
// of today.
func (s *Server) syncCadence(ctx context.Context, id uuid.UUID) error {
	if err := q(ctx).SyncCadence(ctx, db.SyncCadenceParams{ID: id, Today: pgtype.Date{Time: s.today(), Valid: true}}); err != nil {
		return internalError(err)
	}
	return nil
}
