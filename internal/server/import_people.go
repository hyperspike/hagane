package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Who the people of other forges are here (00121; docs/design/importers.md
// §5). The enterprise's owners say, and nobody is matched by a login: that
// would give one person's words, and what they may read, to another.

// mappingProblems is why a change can't be made.
var mappingProblems = map[string]string{
	"unknown_account": "No import of this enterprise's has met this account.",
	"listed_twice":    "The account is listed twice.",
	"unknown_person":  "Nobody in the enterprise has this login or address.",
	"several_people":  "More than one person has this address. Use a login.",
}

func some(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

// personOf is refOf, or nothing for nobody.
func personOf(m map[uuid.UUID]api.PrincipalRef, id uuid.UUID) api.PrincipalRef {
	if id == uuid.Nil {
		return api.PrincipalRef{}
	}
	return refOf(m, &id)
}

func (s *Server) ListImportIdentities(ctx context.Context, req api.ListImportIdentitiesRequestObject) (api.ListImportIdentitiesResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	p := req.Params
	arg := db.ImportIdentitiesParams{EnterpriseID: eid, Search: p.Q, Host: p.Host, Lim: int32(limitOr(p.Limit) + 1)} // #nosec G115 -- the limit is at most 100, the limit parameter's maximum
	if p.Mapped != "" {
		yes := p.Mapped == api.ImportMappedYes
		arg.Mapped = &yes
	}
	after, err := cursorOr(p.Cursor)
	if err != nil {
		return nil, err
	}
	if after != "" {
		id, login, _ := strings.Cut(after, " ")
		u, err := uuid.Parse(id)
		if err != nil {
			return nil, problem(http.StatusBadRequest, "invalid_cursor", "The cursor is not one this API issued.")
		}
		arg.AfterID, arg.AfterLogin = &u, login
	}
	rows, err := q(ctx).ImportIdentities(ctx, arg)
	if err != nil {
		return nil, internalError(err)
	}
	page := api.ImportIdentityPage{Items: []api.ImportIdentity{}}
	if n := limitOr(p.Limit); len(rows) > n {
		rows = rows[:n]
		page.NextCursor = encodeCursor(rows[n-1].ID.String() + " " + strings.ToLower(rows[n-1].Login))
	}
	who := idSet{}
	for _, r := range rows {
		who.add(some(r.MappedTo), some(r.MappedBy))
	}
	by, err := refs(ctx, who.list())
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		i := api.ImportIdentity{Id: r.ID, Host: r.Host, SourceId: r.SourceID, Login: r.Login, Url: under(r.Host, r.Url), Applying: r.Applying,
			Wrote: int(r.Wrote), ConfidentialIssues: int(r.Confidential), Person: personOf(by, r.MappedTo), MappedBy: personOf(by, r.MappedBy)}
		if r.MappedAt.Unix() != 0 {
			i.MappedAt = &r.MappedAt
		}
		page.Items = append(page.Items, i)
	}
	return api.ListImportIdentities200JSONResponse(page), nil
}

// mapIdentities checks changes, and makes them if write is set and none
// has a problem.
func (s *Server) mapIdentities(ctx context.Context, eid uuid.UUID, body *api.MapImportIdentities, write bool) (api.ImportMappingResult, int, error) {
	out := api.ImportMappingResult{Items: []api.ImportMapping{}}
	b, err := json.Marshal(body.Changes)
	if err != nil {
		return out, 0, internalError(err)
	}
	rows, err := q(ctx).MapImportIdentities(ctx, db.MapImportIdentitiesParams{EnterpriseID: eid, Changes: b, Write: write, Now: s.now()})
	if err != nil {
		return out, 0, internalError(err)
	}
	who, bad := idSet{}, 0
	for _, r := range rows {
		who.add(some(r.Was), some(r.Person))
	}
	by, err := refs(ctx, who.list())
	if err != nil {
		return out, 0, err
	}
	for _, r := range rows {
		m := api.ImportMapping{Id: r.ID, Host: r.Host, SourceId: r.SourceID, Login: r.Login, Was: personOf(by, r.Was), Person: personOf(by, r.Person),
			ConfidentialIssues: int(r.Confidential)}
		if r.Problem != "" {
			m.Problem = mappingProblems[r.Problem]
			bad++
		}
		out.Items = append(out.Items, m)
	}
	return out, bad, nil
}

func (s *Server) CheckImportIdentities(ctx context.Context, req api.CheckImportIdentitiesRequestObject) (api.CheckImportIdentitiesResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	out, bad, err := s.mapIdentities(ctx, eid, req.Body, false)
	if err != nil {
		return nil, err
	}
	stateFrom(ctx).detail = map[string]any{"changes": len(out.Items), "problems": bad}
	return api.CheckImportIdentities200JSONResponse(out), nil
}

func (s *Server) MapImportIdentities(ctx context.Context, req api.MapImportIdentitiesRequestObject) (api.MapImportIdentitiesResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	out, bad, err := s.mapIdentities(ctx, eid, req.Body, true)
	if err != nil {
		return nil, err
	}
	if bad > 0 {
		return nil, problem(http.StatusBadRequest, "invalid_mapping", fmt.Sprintf("%d of the %d changes can't be made, so none were.", bad, len(out.Items)))
	}
	type mapped struct {
		Host     string `json:"host"`
		SourceID string `json:"source_id"`
		Login    string `json:"login"`
		Was      string `json:"was"`
		Person   string `json:"person"`
	}
	list := []mapped{}
	for _, m := range out.Items {
		if m.Was.Login != m.Person.Login {
			list = append(list, mapped{m.Host, m.SourceId, m.Login, m.Was.Login, m.Person.Login})
		}
	}
	stateFrom(ctx).detail = map[string]any{"mapped": list}
	return api.MapImportIdentities200JSONResponse(out), nil
}
