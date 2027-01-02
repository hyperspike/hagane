package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Repository transfers. An offer goes to another org of the repo's
// enterprise, and gitdb holds the repo read-only until the new org accepts,
// the offer is withdrawn or declined, or it lapses. Accepting moves the repo
// in Hagane at once (it is the new org's in the same transaction, and gitdb's
// AuthzProvider hears so); gitdb's reconciler moves its git path after.
//
// gitdb is called last, as the service account, so a refusal in Hagane
// leaves nothing in gitdb. An offer made in gitdb before a later failure is
// withdrawn again, so the repo isn't left read-only.

const transferRepoOp = "transferRepository"

func transferAPI(t db.GetTransferRow) (api.Transfer, error) {
	out := api.Transfer{Id: t.ID, RepositoryId: t.RepoID, Name: t.Name, State: api.TransferState(t.State),
		From:      api.OwnerRef{Id: t.FromOrg, Login: t.FromLogin, Kind: api.OwnerRefKindOrg},
		To:        api.OwnerRef{Id: t.ToOrg, Login: t.ToLogin, Kind: api.OwnerRefKindOrg},
		CreatedAt: t.CreatedAt, ExpiresAt: t.ExpiresAt, Teams: []api.TransferTeam{}}
	if t.FromUser != nil { // a personal repository, offered by its user
		out.From = api.OwnerRef{Id: *t.FromUser, Login: t.FromLogin, Kind: api.OwnerRefKindUser}
	}
	if t.DecidedAt != nil {
		out.DecidedAt = *t.DecidedAt
	}
	if err := json.Unmarshal(t.Teams, &out.Teams); err != nil {
		return out, internalError(err)
	}
	return out, nil
}

func (s *Server) transfer(ctx context.Context, id uuid.UUID) (api.Transfer, db.GetTransferRow, error) {
	row, err := q(ctx).GetTransfer(ctx, db.GetTransferParams{ID: id, Now: s.now()})
	if store.NotFound(err) {
		return api.Transfer{}, row, notFound()
	}
	if err != nil {
		return api.Transfer{}, row, internalError(err)
	}
	t, err := transferAPI(row)
	return t, row, err
}

// complete makes the transfer the new org's: Hagane first, then gitdb.
func (s *Server) complete(ctx context.Context, row db.GetTransferRow, teams []api.TransferTeam) error {
	if teams == nil {
		teams = []api.TransferTeam{}
	}
	for i, t := range teams {
		teams[i].Team = strings.ToLower(t.Team)
	}
	js, err := json.Marshal(teams)
	if err != nil {
		return internalError(err)
	}
	repo, err := q(ctx).CompleteTransfer(ctx, db.CompleteTransferParams{ID: row.ID, Teams: js, Now: s.now()})
	switch {
	case store.IsUniqueViolation(err, "repos_live_name"):
		return problem(http.StatusConflict, "name_taken", "The new org has a repository by that name.")
	case store.IsCode(err, "22023"):
		return &Problem{Status: 400, Code: "invalid_request", Title: "Bad Request", Detail: "A team or role isn't the new org's.",
			Errors: []FieldError{{Field: "teams", Message: "each a live team of the new org, with a repo role"}}}
	case err != nil:
		return internalError(err)
	case repo == uuid.Nil:
		return problem(http.StatusConflict, "not_pending", "The transfer isn't pending any more.")
	}
	if err := s.git.AcceptTransfer(AsService(ctx), RepoKey{ID: row.RepoID.String(), GitdbID: row.GitdbID}, row.ToGitdbOrg); err != nil {
		return gitError(err)
	}
	// The wiki (00270) goes with it, offered and taken at once.
	if w, err := q(ctx).RepoWiki(ctx, row.RepoID); err != nil {
		return internalError(err)
	} else if w.WikiGitdbID != 0 {
		k := RepoKey{ID: "wiki-" + row.RepoID.String(), GitdbID: w.WikiGitdbID}
		if _, err := s.git.OfferTransfer(AsService(ctx), k, row.ToGitdbOrg); err != nil {
			return gitError(err)
		}
		if err := s.git.AcceptTransfer(AsService(ctx), k, row.ToGitdbOrg); err != nil {
			return gitError(err)
		}
	}
	emitChange(ctx, "repo.transferred", row.ToOrg, &row.RepoID, map[string]any{
		"repo": map[string]any{"id": row.RepoID, "name": row.Name}, "from": row.FromLogin})
	return nil
}

func (s *Server) TransferRepository(ctx context.Context, req api.TransferRepositoryRequestObject) (api.TransferRepositoryResponseObject, error) {
	p, r := principalFrom(ctx), s.repoFrom(ctx)
	key := string(req.Params.IdempotencyKey)
	if key != "" {
		id, err := q(ctx).GetIdempotencyKey(ctx, db.GetIdempotencyKeyParams{PrincipalID: uuid.MustParse(p.ID), Key: key, Operation: transferRepoOp})
		switch {
		case err == nil:
			t, _, err := s.transfer(ctx, id)
			if err != nil {
				return nil, err
			}
			stateFrom(ctx).replayed = true
			return api.TransferRepository202JSONResponse(t), nil
		case !store.NotFound(err):
			return nil, internalError(err)
		}
	}
	b := req.Body
	to, err := q(ctx).TransferTarget(ctx, b.NewOwner)
	if store.NotFound(err) {
		return nil, problem(http.StatusNotFound, "not_found", "No org has that login.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	switch {
	case to.EnterpriseID.String() != r.Enterprise:
		return nil, &Problem{Status: 400, Code: "invalid_request", Title: "Bad Request", Detail: "A repository moves only to an org of its enterprise.",
			Errors: []FieldError{{Field: "new_owner", Message: "not an org of the repository's enterprise"}}}
	case to.ID.String() == r.OrgID:
		return nil, &Problem{Status: 400, Code: "invalid_request", Title: "Bad Request", Detail: "The repository is the org's already.",
			Errors: []FieldError{{Field: "new_owner", Message: "the repository's own org"}}}
	}
	target, err := q(ctx).AuthorizeOrg(ctx, to.Login)
	if err != nil {
		return nil, internalError(err)
	}
	now := hasPerm(target.Effective, "org.transfers.respond")
	if !now && len(b.Teams) > 0 {
		return nil, &Problem{Status: 400, Code: "invalid_request", Title: "Bad Request",
			Detail: "The new org gives its teams a role when it accepts; you can't accept for it.",
			Errors: []FieldError{{Field: "teams", Message: "only when the transfer completes at once"}}}
	}
	if taken, err := q(ctx).OrgHasRepoNamed(ctx, db.OrgHasRepoNamedParams{OrgID: to.ID, Name: r.Name}); err != nil {
		return nil, internalError(err)
	} else if taken {
		return nil, problem(http.StatusConflict, "name_taken", "The new org has a repository by that name.")
	}
	rid := uuid.MustParse(r.ID)
	if err := q(ctx).LapseTransfers(ctx, db.LapseTransfersParams{RepoID: rid, Now: s.now()}); err != nil {
		return nil, internalError(err)
	}
	id, err := q(ctx).CreateTransfer(ctx, db.CreateTransferParams{RepoID: rid, ToOrg: to.ID, OfferedBy: uuid.MustParse(p.ID),
		Now: s.now(), ExpiresAt: s.now().Add(7 * 24 * time.Hour)})
	if store.IsUniqueViolation(err, "repo_transfers_pending") {
		return nil, problem(http.StatusConflict, "transfer_pending", "The repository is on offer already; withdraw that first.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	if key != "" {
		if err := q(ctx).PutIdempotencyKey(ctx, db.PutIdempotencyKeyParams{PrincipalID: uuid.MustParse(p.ID), Key: key,
			Operation: transferRepoOp, ResourceID: id}); err != nil {
			return nil, internalError(err)
		}
	}
	gctx := AsService(ctx)
	expires, err := s.git.OfferTransfer(gctx, r.key(), to.GitdbOrg)
	if err != nil {
		return nil, gitError(err)
	}
	ok := false
	defer func() {
		if !ok {
			// Hagane's side rolls back; take gitdb's offer back too.
			if err := s.git.CancelTransfer(context.WithoutCancel(gctx), r.key(), r.GitdbOrg); err != nil {
				slog.Error("transfer: withdrawing gitdb's offer after a failure", "repo", r.ID, "err", err)
			}
		}
	}()
	if err := q(ctx).SetTransferExpiry(ctx, db.SetTransferExpiryParams{ID: id, ExpiresAt: expires}); err != nil {
		return nil, internalError(err)
	}
	if now {
		_, row, err := s.transfer(ctx, id)
		if err != nil {
			return nil, err
		}
		if err := s.complete(ctx, row, b.Teams); err != nil {
			return nil, err
		}
	}
	t, _, err := s.transfer(ctx, id)
	if err != nil {
		return nil, err
	}
	ok = true
	stateFrom(ctx).resource = "repo:" + r.ID
	return api.TransferRepository202JSONResponse(t), nil
}

func hasPerm(perms []string, p string) bool {
	for _, x := range perms {
		if x == p {
			return true
		}
	}
	return false
}

func (s *Server) CancelRepositoryTransfer(ctx context.Context, _ api.CancelRepositoryTransferRequestObject) (api.CancelRepositoryTransferResponseObject, error) {
	p, r := principalFrom(ctx), s.repoFrom(ctx)
	rid := uuid.MustParse(r.ID)
	id, err := q(ctx).PendingTransfer(ctx, db.PendingTransferParams{RepoID: rid, Now: s.now()})
	if store.NotFound(err) {
		return nil, problem(http.StatusNotFound, "not_found", "The repository isn't on offer.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	by := uuid.MustParse(p.ID)
	if _, err := q(ctx).DecideTransfer(ctx, db.DecideTransferParams{ID: id, State: "cancelled", Now: s.now(), By: by}); err != nil {
		return nil, internalError(err)
	}
	if err := s.git.CancelTransfer(AsService(ctx), r.key(), r.GitdbOrg); err != nil && !isNotFound(err) {
		return nil, gitError(err)
	}
	stateFrom(ctx).resource = "repo:" + r.ID
	return api.CancelRepositoryTransfer204Response{}, nil
}

// isNotFound is gitdb having no such offer: it lapsed there already.
func isNotFound(err error) bool {
	var p *Problem
	return errors.As(err, &p) && p.Status == http.StatusNotFound
}

// offered is the org's pending transfer by id, or 404.
func (s *Server) offered(ctx context.Context, org string, id uuid.UUID) (api.Transfer, db.GetTransferRow, error) {
	oid, err := orgID(ctx, org)
	if err != nil {
		return api.Transfer{}, db.GetTransferRow{}, err
	}
	t, row, err := s.transfer(ctx, id)
	if err != nil {
		return t, row, err
	}
	if row.ToOrg != oid {
		return t, row, notFound()
	}
	if t.State != api.TransferStatePending {
		return t, row, problem(http.StatusConflict, "not_pending", "The transfer is "+string(t.State)+".")
	}
	return t, row, nil
}

func (s *Server) ListOrgTransfers(ctx context.Context, req api.ListOrgTransfersRequestObject) (api.ListOrgTransfersResponseObject, error) {
	after, err := cursorOr(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	afterAt, afterID := time.Time{}, ""
	if after != "" {
		at, id, _ := strings.Cut(after, "\x00")
		if afterAt, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return nil, problem(http.StatusBadRequest, "invalid_cursor", "The cursor is not one this API issued.")
		}
		afterID = id
	}
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	limit := limitOr(req.Params.Limit)
	ids, err := q(ctx).ListOrgTransfers(ctx, db.ListOrgTransfersParams{OrgID: oid, Now: s.now(), AfterAt: afterAt, AfterID: afterID,
		Lim: int32(limit + 1)}) // #nosec G115 -- limit is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	page := api.TransferPage{Items: []api.Transfer{}}
	for i, id := range ids {
		if i == limit {
			last := page.Items[limit-1]
			page.NextCursor = encodeCursor(last.CreatedAt.Format(time.RFC3339Nano) + "\x00" + last.Id.String())
			break
		}
		t, _, err := s.transfer(ctx, id)
		if err != nil {
			return nil, err
		}
		page.Items = append(page.Items, t)
	}
	return api.ListOrgTransfers200JSONResponse(page), nil
}

func (s *Server) AcceptRepositoryTransfer(ctx context.Context, req api.AcceptRepositoryTransferRequestObject) (api.AcceptRepositoryTransferResponseObject, error) {
	_, row, err := s.offered(ctx, req.Org, req.TransferId)
	if err != nil {
		return nil, err
	}
	var teams []api.TransferTeam
	if req.Body != nil {
		teams = req.Body.Teams
	}
	if err := s.complete(ctx, row, teams); err != nil {
		return nil, err
	}
	t, _, err := s.transfer(ctx, row.ID)
	if err != nil {
		return nil, err
	}
	stateFrom(ctx).resource = "repo:" + row.RepoID.String()
	return api.AcceptRepositoryTransfer200JSONResponse(t), nil
}

func (s *Server) RejectRepositoryTransfer(ctx context.Context, req api.RejectRepositoryTransferRequestObject) (api.RejectRepositoryTransferResponseObject, error) {
	_, row, err := s.offered(ctx, req.Org, req.TransferId)
	if err != nil {
		return nil, err
	}
	p := principalFrom(ctx)
	if _, err := q(ctx).DecideTransfer(ctx, db.DecideTransferParams{ID: row.ID, State: "rejected", Now: s.now(), By: uuid.MustParse(p.ID)}); err != nil {
		if store.NotFound(err) {
			return nil, problem(http.StatusConflict, "not_pending", "The transfer isn't pending any more.")
		}
		return nil, internalError(err)
	}
	if err := s.git.CancelTransfer(AsService(ctx), RepoKey{ID: row.RepoID.String(), GitdbID: row.GitdbID}, row.ToGitdbOrg); err != nil && !isNotFound(err) {
		return nil, gitError(err)
	}
	stateFrom(ctx).resource = "repo:" + row.RepoID.String()
	return api.RejectRepositoryTransfer204Response{}, nil
}
