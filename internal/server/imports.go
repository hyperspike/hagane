package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Imports (00111; docs/design/importers.md §3), as an org's owners run
// them: plan, start, look, perhaps sync, then finish or cancel. The work
// itself is the worker's (import_worker.go). Until an import is finished
// its repos are closed (repos.importing).

func (s *Server) importOrg(ctx context.Context, org string) (uuid.UUID, error) {
	o, err := q(ctx).AuthorizeOrg(ctx, org)
	if err != nil {
		return uuid.Nil, internalError(err)
	}
	return o.OrgID, nil
}

func importAPI(r db.ImportsRow, by map[uuid.UUID]api.PrincipalRef) api.Import {
	return api.Import{Id: r.ID, Connection: r.Connection, Kind: api.ImportSourceKind(r.Kind), Host: r.Host, State: api.ImportState(r.State),
		AcceptMissingLfs: r.AcceptMissingLfs, CreatedBy: refOf(by, &r.CreatedBy), CreatedAt: r.CreatedAt, StartedAt: timeOrNil(r.StartedAt),
		FinishedAt: timeOrNil(r.FinishedAt), CancelledAt: timeOrNil(r.CancelledAt), RepoCount: int(r.Repos), DoneCount: int(r.Done), FailedCount: int(r.Failed)}
}

// importOf reads an import, with its repos.
func (s *Server) importOf(ctx context.Context, oid, id uuid.UUID) (api.Import, []db.ImportReposRow, error) {
	rows, err := q(ctx).Imports(ctx, db.ImportsParams{OrgID: oid, ID: &id, Lim: 1})
	if err != nil {
		return api.Import{}, nil, internalError(err)
	}
	if len(rows) == 0 {
		return api.Import{}, nil, problem(http.StatusNotFound, "not_found", "The org has no such import.")
	}
	by, err := refs(ctx, []uuid.UUID{rows[0].CreatedBy})
	if err != nil {
		return api.Import{}, nil, internalError(err)
	}
	repos, err := q(ctx).ImportRepos(ctx, db.ImportReposParams{OrgID: oid, ImportID: id})
	if err != nil {
		return api.Import{}, nil, internalError(err)
	}
	out := importAPI(rows[0], by)
	out.Repos = []api.ImportRepo{}
	for _, r := range repos {
		x := api.ImportRepo{Id: r.ID, Source: r.Source, Name: r.Name, Visibility: api.Visibility(r.Visibility), State: api.ImportRepoState(r.State),
			Phase: api.ImportPhase(r.Phase), Description: r.Description, DefaultBranch: r.DefaultBranch, Problem: r.LastError, UpdatedAt: r.UpdatedAt}
		if err := json.Unmarshal(r.Plan, &x.Plan); err != nil {
			return api.Import{}, nil, internalError(err)
		}
		if err := json.Unmarshal(r.Report, &x.Report); err != nil {
			return api.Import{}, nil, internalError(err)
		}
		if r.LastError != "" && r.NotBefore.After(s.now()) && (r.State == "planning" || r.State == "importing") {
			x.RetryAt = &r.NotBefore
		}
		out.Repos = append(out.Repos, x)
	}
	return out, repos, nil
}

// importAudited puts the import in the request's audit record.
func importAudited(ctx context.Context, i api.Import, more map[string]any) {
	srcs := make([]string, len(i.Repos))
	for n, r := range i.Repos {
		srcs[n] = r.Source + " as " + r.Name
	}
	d := map[string]any{"host": i.Host, "connection": i.Connection, "repos": srcs}
	for k, v := range more {
		d[k] = v
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "import:"+i.Id.String(), d
}

func (s *Server) ListImports(ctx context.Context, req api.ListImportsRequestObject) (api.ListImportsResponseObject, error) {
	oid, err := s.importOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	lim := limitOr(req.Params.Limit)
	arg := db.ImportsParams{OrgID: oid, Lim: int32(lim) + 1} // #nosec G115 -- lim is at most 100, the limit parameter's maximum
	if c := string(req.Params.Cursor); c != "" {
		at, id, err := decodeNotificationCursor(c)
		if err != nil {
			return nil, err
		}
		arg.BeforeAt, arg.BeforeID = &at, &id
	}
	rows, err := q(ctx).Imports(ctx, arg)
	if err != nil {
		return nil, internalError(err)
	}
	page := api.ImportPage{Items: []api.Import{}}
	if len(rows) > lim {
		rows = rows[:lim]
		page.NextCursor = encodeCursor(strconv.FormatInt(rows[lim-1].CreatedAt.UnixMicro(), 10) + "|" + rows[lim-1].ID.String())
	}
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.CreatedBy
	}
	by, err := refs(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	for _, r := range rows {
		page.Items = append(page.Items, importAPI(r, by))
	}
	return api.ListImports200JSONResponse(page), nil
}

func (s *Server) GetImport(ctx context.Context, req api.GetImportRequestObject) (api.GetImportResponseObject, error) {
	oid, err := s.importOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	i, _, err := s.importOf(ctx, oid, req.ImportId)
	if err != nil {
		return nil, err
	}
	return api.GetImport200JSONResponse(i), nil
}

func (s *Server) CreateImport(ctx context.Context, req api.CreateImportRequestObject) (api.CreateImportResponseObject, error) {
	oid, err := s.importOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	type repo struct {
		Source     string `json:"source"`
		Name       string `json:"name"`
		Visibility string `json:"visibility"`
		Epics      bool   `json:"epics"`
	}
	repos := make([]repo, 0, len(req.Body.Repos))
	names, sources, groups := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, r := range req.Body.Repos {
		x := repo{Source: r.Source, Name: r.Name, Visibility: string(r.Visibility), Epics: r.Epics}
		if x.Epics {
			g := strings.ToLower(gitlabGroup(r.Source))
			if groups[g] {
				return nil, invalid("repos", "only one repo may take the epics of "+gitlabGroup(r.Source))
			}
			groups[g] = true
		}
		if x.Name == "" {
			x.Name = gitlabSourceName(r.Source)
		}
		if x.Visibility == "" {
			x.Visibility = "private"
		}
		if err := checkRepoName(x.Name); err != nil {
			return nil, err
		}
		if n := strings.ToLower(x.Name); names[n] {
			return nil, invalid("repos", "two would be named "+x.Name)
		} else {
			names[n] = true
		}
		if n := strings.ToLower(x.Source); sources[n] {
			return nil, invalid("repos", x.Source+" is there twice")
		} else {
			sources[n] = true
		}
		repos = append(repos, x)
	}
	if len(groups) > 0 {
		cs, err := q(ctx).OrgImportConnections(ctx, oid)
		if err != nil {
			return nil, internalError(err)
		}
		if i := slices.IndexFunc(cs, func(c db.OrgImportConnectionsRow) bool { return c.ID == req.Body.ConnectionId }); i >= 0 && cs[i].Kind != "gitlab" {
			return nil, invalid("repos", "only GitLab has epics")
		}
	}
	b, err := json.Marshal(repos)
	if err != nil {
		return nil, internalError(err)
	}
	id, err := q(ctx).CreateImport(ctx, db.CreateImportParams{ID: uuid.New(), OrgID: oid, ConnectionID: req.Body.ConnectionId, Repos: b, Now: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if id == uuid.Nil {
		return nil, invalid("connection_id", "the org has no such connection: an enterprise owner gives orgs theirs")
	}
	i, _, err := s.importOf(ctx, oid, id)
	if err != nil {
		return nil, err
	}
	importAudited(ctx, i, nil)
	return api.CreateImport201JSONResponse(i), nil
}

// importConflict is a change an import's state doesn't allow.
func importConflict(err error, detail string) error {
	if store.IsCode(err, "55000") {
		return problem(http.StatusConflict, "import_state", detail)
	}
	return internalError(err)
}

func (s *Server) UpdateImport(ctx context.Context, req api.UpdateImportRequestObject) (api.UpdateImportResponseObject, error) {
	oid, err := s.importOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	was, _, err := s.importOf(ctx, oid, req.ImportId)
	if err != nil {
		return nil, err
	}
	changes := []api.ImportRepoChange{}
	if req.Body.Repos != nil {
		changes = *req.Body.Repos
	}
	to := map[uuid.UUID]string{}
	for _, c := range changes {
		if c.Name != nil {
			if err := checkRepoName(*c.Name); err != nil {
				return nil, err
			}
			to[c.Id] = *c.Name
		}
	}
	names := map[string]bool{}
	for _, r := range was.Repos {
		n := r.Name
		if v, ok := to[r.Id]; ok {
			n = v
		}
		if names[strings.ToLower(n)] {
			return nil, invalid("repos", "two would be named "+n)
		}
		names[strings.ToLower(n)] = true
	}
	b, err := json.Marshal(changes)
	if err != nil {
		return nil, internalError(err)
	}
	if err := q(ctx).UpdateImport(ctx, db.UpdateImportParams{OrgID: oid, ID: was.Id, AcceptMissingLfs: req.Body.AcceptMissingLfs, Repos: b, Now: s.now()}); err != nil {
		return nil, importConflict(err, "The import has started, so its repos can't be changed. Once it is over, nothing can.")
	}
	i, _, err := s.importOf(ctx, oid, was.Id)
	if err != nil {
		return nil, err
	}
	importAudited(ctx, i, map[string]any{"accept_missing_lfs": i.AcceptMissingLfs})
	return api.UpdateImport200JSONResponse(i), nil
}

// runImport starts an import's repos, or with again fetches those that
// arrived once more.
func (s *Server) runImport(ctx context.Context, org string, id uuid.UUID, again bool) (api.Import, error) {
	oid, err := s.importOrg(ctx, org)
	if err != nil {
		return api.Import{}, err
	}
	i, rows, err := s.importOf(ctx, oid, id)
	if err != nil {
		return api.Import{}, err
	}
	if again && i.State != api.ImportStateImported {
		return api.Import{}, problem(http.StatusConflict, "import_state", "Only an import whose repos have arrived, and which isn't finished, can be synced.")
	}
	if !again {
		for n, r := range i.Repos {
			if r.State != api.ImportRepoStatePlanned {
				continue
			}
			for _, p := range r.Plan {
				if p.Level == api.ImportNoteError {
					return api.Import{}, problem(http.StatusConflict, "import_blocked", r.Source+": "+p.Message)
				}
			}
			if rows[n].HasLfs && s.blobs == nil && !i.AcceptMissingLfs {
				return api.Import{}, problem(http.StatusConflict, "lfs_not_accepted",
					r.Source+" keeps files in Git LFS, and this server has nowhere to keep them. Accept that (accept_missing_lfs) to import it without them.")
			}
		}
	}
	n, err := q(ctx).GoImport(ctx, db.GoImportParams{OrgID: oid, ID: id, Again: again, Now: s.now()})
	if err != nil {
		return api.Import{}, importConflict(err, "The import can't run now: it is still being planned, or it is over.")
	}
	if n == 0 {
		return api.Import{}, problem(http.StatusConflict, "import_state", "There is nothing to start: every repo has arrived or is arriving.")
	}
	if i, _, err = s.importOf(ctx, oid, id); err != nil {
		return api.Import{}, err
	}
	importAudited(ctx, i, map[string]any{"queued": n, "accept_missing_lfs": i.AcceptMissingLfs})
	return i, nil
}

func (s *Server) StartImport(ctx context.Context, req api.StartImportRequestObject) (api.StartImportResponseObject, error) {
	i, err := s.runImport(ctx, req.Org, req.ImportId, false)
	if err != nil {
		return nil, err
	}
	return api.StartImport200JSONResponse(i), nil
}

func (s *Server) SyncImport(ctx context.Context, req api.SyncImportRequestObject) (api.SyncImportResponseObject, error) {
	i, err := s.runImport(ctx, req.Org, req.ImportId, true)
	if err != nil {
		return nil, err
	}
	return api.SyncImport200JSONResponse(i), nil
}

func (s *Server) FinishImport(ctx context.Context, req api.FinishImportRequestObject) (api.FinishImportResponseObject, error) {
	oid, err := s.importOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	i, rows, err := s.importOf(ctx, oid, req.ImportId)
	if err != nil {
		return nil, err
	}
	if i.State != api.ImportStateImported {
		return nil, problem(http.StatusConflict, "import_state", "An import is finished once its repos have arrived.")
	}
	opened := []map[string]any{}
	for _, r := range rows {
		if r.State != "imported" {
			continue
		}
		tip, _, err := s.git.Branch(AsService(ctx), RepoKey{ID: r.RepoID.String(), GitdbID: r.GitdbID}, r.DefaultBranch)
		if err != nil {
			return nil, gitError(err)
		}
		if err := q(ctx).OpenImportRepo(ctx, db.OpenImportRepoParams{OrgID: oid, ImportID: i.Id, ID: r.ID, Tip: tip, Now: s.now()}); err != nil {
			return nil, importConflict(err, r.Name+" isn't ready to open. Read the import again.")
		}
		row, err := q(ctx).GetRepo(ctx, r.RepoID)
		if err != nil {
			return nil, internalError(err)
		}
		// Not from where: whoever reads this repo may not read that one.
		emitRepo(ctx, "repo.imported", fromGetRepo(row), nil)
		sum := sha256.Sum256(r.Report)
		opened = append(opened, map[string]any{"repo": "repo:" + r.RepoID.String(), "source": r.Source, "report_sha256": hex.EncodeToString(sum[:])})
	}
	if len(opened) == 0 {
		return nil, problem(http.StatusConflict, "import_state", "No repo has arrived: start the failed ones again, or cancel.")
	}
	out, _, err := s.importOf(ctx, oid, i.Id)
	if err != nil {
		return nil, err
	}
	// The one rule an import is excused from (internal/authz) is on record.
	importAudited(ctx, out, map[string]any{"opened": opened, "excused": "required_signatures, for the imported history"})
	return api.FinishImport200JSONResponse(out), nil
}

func (s *Server) CancelImport(ctx context.Context, req api.CancelImportRequestObject) (api.CancelImportResponseObject, error) {
	oid, err := s.importOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	i, _, err := s.importOf(ctx, oid, req.ImportId)
	if err != nil {
		return nil, err
	}
	gone, err := q(ctx).CancelImport(ctx, db.CancelImportParams{OrgID: oid, ID: i.Id, Now: s.now()})
	if err != nil {
		return nil, importConflict(err, "The import is over.")
	}
	for _, r := range gone {
		if r.GitdbID == 0 {
			continue
		}
		// As DeleteRepository does: the name is free in gitdb too.
		if err := s.git.RenameRepo(AsService(ctx), RepoKey{ID: r.RepoID.String(), GitdbID: r.GitdbID}, tombstone(r.RepoID.String()), 0); err != nil {
			return nil, gitError(err)
		}
	}
	out, _, err := s.importOf(ctx, oid, i.Id)
	if err != nil {
		return nil, err
	}
	importAudited(ctx, out, map[string]any{"deleted": len(gone)})
	return api.CancelImport200JSONResponse(out), nil
}
