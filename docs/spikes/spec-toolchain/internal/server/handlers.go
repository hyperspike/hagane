package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"hyperspike.io/sdlc/spikes/spectoolchain/internal/api"
)

var _ api.StrictServerInterface = (*Server)(nil)

func (s *Server) repoFrom(ctx context.Context) *repoRow {
	r, _ := ctx.Value(repoKey).(*repoRow)
	return r
}

func (s *Server) toAPI(r *repoRow) api.Repository {
	kind := api.OwnerRefKind("org")
	return api.Repository{
		Id:            uuid.MustParse(r.ID),
		EnterpriseId:  uuid.MustParse(r.Enterprise),
		Owner:         api.OwnerRef{Id: uuid.NewSHA1(uuid.NameSpaceOID, []byte(r.Owner)), Login: r.Owner, Kind: kind},
		Name:          r.Name,
		FullName:      r.Owner + "/" + r.Name,
		Description:   r.Description,
		Visibility:    api.Visibility(r.Visibility),
		DefaultBranch: r.DefaultBranch,
		ObjectFormat:  api.RepositoryObjectFormat(r.ObjectFormat),
		Archived:      r.Archived,
		DeletedAt:     r.DeletedAt,
		CreatedAt:     r.Created,
		UpdatedAt:     r.Updated,
	}
}

func etag(r *repoRow) string { return fmt.Sprintf(`"v%d"`, r.Version) }

// Cursors are opaque to clients; here, the last item's sort key.
func encodeCursor(key string) string { return base64.RawURLEncoding.EncodeToString([]byte(key)) }

func decodeCursor(c string) (string, error) {
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return "", problem(http.StatusBadRequest, "invalid_cursor", "The cursor is not one this API issued.")
	}
	return string(b), nil
}

// limitOr is only a guard: the validator fills in the spec's default (30).
func limitOr(l api.LimitParam) int {
	if l == 0 {
		panic("limit default not applied by the validator")
	}
	return int(l)
}

// --- repositories ---

func (s *Server) GetRepository(ctx context.Context, _ api.GetRepositoryRequestObject) (api.GetRepositoryResponseObject, error) {
	r := s.repoFrom(ctx)
	return api.GetRepository200JSONResponse{Body: s.toAPI(r), Headers: api.GetRepository200ResponseHeaders{ETag: etag(r)}}, nil
}

func (s *Server) GetRepositoryById(ctx context.Context, _ api.GetRepositoryByIdRequestObject) (api.GetRepositoryByIdResponseObject, error) {
	r := s.repoFrom(ctx)
	return api.GetRepositoryById200JSONResponse{Body: s.toAPI(r), Headers: api.GetRepositoryById200ResponseHeaders{ETag: etag(r)}}, nil
}

func (s *Server) ListOrgRepositories(ctx context.Context, req api.ListOrgRepositoriesRequestObject) (api.ListOrgRepositoriesResponseObject, error) {
	after := ""
	if req.Params.Cursor != "" {
		var err error
		if after, err = decodeCursor(req.Params.Cursor); err != nil {
			return nil, err
		}
	}
	wantDeleted := req.Params.State == "deleted"
	p := principalFrom(ctx)
	s.mu.Lock()
	var rows []*repoRow
	for _, r := range s.repos {
		if r.Owner != req.Org || r.DeletedAt.IsZero() == wantDeleted || r.Name <= after {
			continue
		}
		rows = append(rows, r)
	}
	s.mu.Unlock()
	sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })

	// Visibility filtering per row. In the forge this is the RLS policy, so
	// a page is never short because rows were filtered after the query.
	need := "repo.metadata.read"
	if wantDeleted {
		need = "repo.restore"
	}
	cred := credentialFrom(ctx)
	page := api.RepositoryPage{Items: []api.Repository{}}
	limit := limitOr(req.Params.Limit)
	for _, r := range rows {
		if !narrow(cred, s.principalPerms(p, r), r.ID, visibilityPerms(p, r))[need] {
			continue
		}
		if len(page.Items) == limit {
			page.NextCursor = encodeCursor(page.Items[len(page.Items)-1].Name)
			break
		}
		page.Items = append(page.Items, s.toAPI(r))
	}
	return api.ListOrgRepositories200JSONResponse(page), nil
}

func (s *Server) CreateOrgRepository(ctx context.Context, req api.CreateOrgRepositoryRequestObject) (api.CreateOrgRepositoryResponseObject, error) {
	p := principalFrom(ctx)
	idemKey := ""
	if req.Params.IdempotencyKey != "" {
		idemKey = p.ID + "\x00" + req.Params.IdempotencyKey
		s.mu.Lock()
		id, seen := s.idem[idemKey]
		r := s.repos[id]
		s.mu.Unlock()
		if seen {
			stateFrom(ctx).replayed = true
			return api.CreateOrgRepository201JSONResponse{Body: s.toAPI(r), Headers: api.CreateOrgRepository201ResponseHeaders{ETag: etag(r)}}, nil
		}
	}
	b := req.Body
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.repos {
		if r.Owner == req.Org && strings.EqualFold(r.Name, b.Name) && r.DeletedAt.IsZero() {
			return nil, problem(http.StatusConflict, "name_taken", "A repository with that name exists.")
		}
	}
	now := s.now()
	r := &repoRow{
		ID: uuid.NewString(), Enterprise: s.orgs[req.Org], Owner: req.Org, Name: b.Name,
		Description: b.Description, Visibility: string(b.Visibility), DefaultBranch: b.DefaultBranch,
		ObjectFormat: string(b.ObjectFormat), Version: 1, Created: now, Updated: now,
		Branches: map[string]string{}, DeletedBranches: map[string]branchTomb{},
	}
	// Spec defaults (visibility, default_branch, object_format) are filled in
	// by the request validator before the body reaches the handler.
	if b.AutoInit {
		r.Branches[r.DefaultBranch] = randomCommit()
	}
	s.repos[r.ID] = r
	if idemKey != "" {
		s.idem[idemKey] = r.ID
	}
	stateFrom(ctx).resource = "repo:" + r.ID
	return api.CreateOrgRepository201JSONResponse{Body: s.toAPI(r), Headers: api.CreateOrgRepository201ResponseHeaders{ETag: etag(r)}}, nil
}

func (s *Server) UpdateRepository(ctx context.Context, req api.UpdateRepositoryRequestObject) (api.UpdateRepositoryResponseObject, error) {
	if req.Params.IfMatch == "" {
		return nil, problem(http.StatusPreconditionRequired, "if_match_required", "Send If-Match with the ETag from a read.")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.repoFrom(ctx)
	if string(req.Params.IfMatch) != etag(r) {
		return nil, problem(http.StatusPreconditionFailed, "stale", "The repository changed since you read it.")
	}
	b := req.Body
	if b.DefaultBranch != nil {
		if _, ok := r.Branches[*b.DefaultBranch]; !ok {
			return nil, &Problem{Status: 400, Code: "invalid_request", Title: "Bad Request", Detail: "default_branch must exist.",
				Errors: []FieldError{{Field: "default_branch", Message: "no such branch"}}}
		}
		r.DefaultBranch = *b.DefaultBranch
	}
	if b.Name != nil {
		r.Name = *b.Name
	}
	if b.Description != nil {
		r.Description = *b.Description
	}
	if b.Visibility != nil {
		r.Visibility = string(*b.Visibility)
	}
	if b.Archived != nil {
		r.Archived = *b.Archived
	}
	r.Version++
	r.Updated = s.now()
	return api.UpdateRepository200JSONResponse{Body: s.toAPI(r), Headers: api.UpdateRepository200ResponseHeaders{ETag: etag(r)}}, nil
}

func (s *Server) DeleteRepository(ctx context.Context, _ api.DeleteRepositoryRequestObject) (api.DeleteRepositoryResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.repoFrom(ctx)
	r.DeletedAt = s.now()
	r.Version++
	return api.DeleteRepository204Response{}, nil
}

func (s *Server) RestoreRepository(ctx context.Context, _ api.RestoreRepositoryRequestObject) (api.RestoreRepositoryResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.repoFrom(ctx)
	if r.DeletedAt.IsZero() {
		return nil, problem(http.StatusConflict, "not_deleted", "The repository is not deleted.")
	}
	for _, o := range s.repos {
		if o != r && o.Owner == r.Owner && strings.EqualFold(o.Name, r.Name) && o.DeletedAt.IsZero() {
			return nil, problem(http.StatusConflict, "name_taken", "Another repository now has this name.")
		}
	}
	r.DeletedAt = time.Time{}
	r.Version++
	return api.RestoreRepository200JSONResponse(s.toAPI(r)), nil
}

// --- branches ---

// refName approximates git check-ref-format for a branch name; gitdb
// re-checks. Names are always passed to git as data, never as options.
var refName = regexp.MustCompile(`^[^\x00-\x20\x7f~^:?*\[\\]+$`)

func validBranch(n string) bool {
	return refName.MatchString(n) && !strings.HasPrefix(n, "-") && !strings.HasPrefix(n, "/") &&
		!strings.HasSuffix(n, "/") && !strings.HasSuffix(n, ".lock") && !strings.HasSuffix(n, ".") &&
		!strings.Contains(n, "..") && !strings.Contains(n, "//") && !strings.Contains(n, "@{") && n != "@"
}

func (s *Server) ListBranches(ctx context.Context, req api.ListBranchesRequestObject) (api.ListBranchesResponseObject, error) {
	after := ""
	if req.Params.Cursor != "" {
		var err error
		if after, err = decodeCursor(req.Params.Cursor); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.repoFrom(ctx)
	var names []string
	if req.Params.State == "deleted" {
		for n := range r.DeletedBranches {
			names = append(names, n)
		}
	} else {
		for n := range r.Branches {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	page := api.BranchPage{Items: []api.Branch{}}
	limit := limitOr(req.Params.Limit)
	for _, n := range names {
		if n <= after {
			continue
		}
		if len(page.Items) == limit {
			page.NextCursor = encodeCursor(page.Items[len(page.Items)-1].Name)
			break
		}
		b := api.Branch{Name: n, Commit: r.Branches[n]}
		if t, ok := r.DeletedBranches[n]; ok && req.Params.State == "deleted" {
			b.Commit, b.DeletedAt = t.Commit, t.At
		}
		page.Items = append(page.Items, b)
	}
	return api.ListBranches200JSONResponse(page), nil
}

func (s *Server) GetBranch(ctx context.Context, req api.GetBranchRequestObject) (api.GetBranchResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.repoFrom(ctx)
	c, ok := r.Branches[req.Branch]
	if !ok {
		return nil, notFound()
	}
	return api.GetBranch200JSONResponse{Name: req.Branch, Commit: c, Protected: req.Branch == r.DefaultBranch}, nil
}

func (s *Server) CreateBranch(ctx context.Context, req api.CreateBranchRequestObject) (api.CreateBranchResponseObject, error) {
	b := req.Body
	if !validBranch(b.Name) {
		return nil, &Problem{Status: 400, Code: "invalid_request", Title: "Bad Request", Detail: "Invalid branch name.",
			Errors: []FieldError{{Field: "name", Message: "not a valid git branch name"}}}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.repoFrom(ctx)
	if _, ok := r.Branches[b.Name]; ok {
		return nil, problem(http.StatusConflict, "exists", "The branch exists.")
	}
	commit, ok := r.Branches[b.From]
	if !ok {
		if !regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`).MatchString(b.From) {
			return nil, problem(http.StatusBadRequest, "no_such_ref", "from must be a branch or a full commit id.")
		}
		commit = b.From
	}
	r.Branches[b.Name] = commit
	delete(r.DeletedBranches, b.Name)
	return api.CreateBranch201JSONResponse{Name: b.Name, Commit: commit}, nil
}

func (s *Server) DeleteBranch(ctx context.Context, req api.DeleteBranchRequestObject) (api.DeleteBranchResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.repoFrom(ctx)
	c, ok := r.Branches[req.Branch]
	if !ok {
		return nil, notFound()
	}
	if req.Branch == r.DefaultBranch {
		return nil, problem(http.StatusConflict, "default_branch", "The default branch can't be deleted.")
	}
	delete(r.Branches, req.Branch)
	r.DeletedBranches[req.Branch] = branchTomb{Commit: c, At: s.now()}
	return api.DeleteBranch204Response{}, nil
}

func (s *Server) RestoreBranch(ctx context.Context, req api.RestoreBranchRequestObject) (api.RestoreBranchResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.repoFrom(ctx)
	t, ok := r.DeletedBranches[req.Branch]
	if !ok {
		return nil, notFound()
	}
	if _, exists := r.Branches[req.Branch]; exists {
		return nil, problem(http.StatusConflict, "exists", "A branch with this name exists.")
	}
	r.Branches[req.Branch] = t.Commit
	delete(r.DeletedBranches, req.Branch)
	return api.RestoreBranch200JSONResponse{Name: req.Branch, Commit: t.Commit}, nil
}

func (s *Server) RenameBranch(ctx context.Context, req api.RenameBranchRequestObject) (api.RenameBranchResponseObject, error) {
	if !validBranch(req.Body.NewName) {
		return nil, problem(http.StatusBadRequest, "invalid_request", "Invalid branch name.")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.repoFrom(ctx)
	c, ok := r.Branches[req.Branch]
	if !ok {
		return nil, notFound()
	}
	if _, exists := r.Branches[req.Body.NewName]; exists {
		return nil, problem(http.StatusConflict, "exists", "A branch with the new name exists.")
	}
	delete(r.Branches, req.Branch)
	r.Branches[req.Body.NewName] = c
	if r.DefaultBranch == req.Branch {
		r.DefaultBranch = req.Body.NewName
	}
	return api.RenameBranch200JSONResponse{Name: req.Body.NewName, Commit: c}, nil
}

func randomCommit() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// --- not built in the spike ---

func notImplemented() error {
	return problem(http.StatusNotImplemented, "not_implemented", "Not built in the spike.")
}

func (s *Server) CreateUserRepository(context.Context, api.CreateUserRepositoryRequestObject) (api.CreateUserRepositoryResponseObject, error) {
	return nil, notImplemented()
}
func (s *Server) TransferRepository(context.Context, api.TransferRepositoryRequestObject) (api.TransferRepositoryResponseObject, error) {
	return nil, notImplemented()
}
func (s *Server) CancelRepositoryTransfer(context.Context, api.CancelRepositoryTransferRequestObject) (api.CancelRepositoryTransferResponseObject, error) {
	return nil, notImplemented()
}
func (s *Server) AcceptRepositoryTransfer(context.Context, api.AcceptRepositoryTransferRequestObject) (api.AcceptRepositoryTransferResponseObject, error) {
	return nil, notImplemented()
}
func (s *Server) RejectRepositoryTransfer(context.Context, api.RejectRepositoryTransferRequestObject) (api.RejectRepositoryTransferResponseObject, error) {
	return nil, notImplemented()
}
func (s *Server) ListForks(context.Context, api.ListForksRequestObject) (api.ListForksResponseObject, error) {
	return nil, notImplemented()
}
func (s *Server) CreateFork(context.Context, api.CreateForkRequestObject) (api.CreateForkResponseObject, error) {
	return nil, notImplemented()
}
func (s *Server) GetTopics(context.Context, api.GetTopicsRequestObject) (api.GetTopicsResponseObject, error) {
	return nil, notImplemented()
}
func (s *Server) ReplaceTopics(context.Context, api.ReplaceTopicsRequestObject) (api.ReplaceTopicsResponseObject, error) {
	return nil, notImplemented()
}
func (s *Server) GetProperties(context.Context, api.GetPropertiesRequestObject) (api.GetPropertiesResponseObject, error) {
	return nil, notImplemented()
}
func (s *Server) ReplaceProperties(context.Context, api.ReplacePropertiesRequestObject) (api.ReplacePropertiesResponseObject, error) {
	return nil, notImplemented()
}
func (s *Server) SyncForkBranch(context.Context, api.SyncForkBranchRequestObject) (api.SyncForkBranchResponseObject, error) {
	return nil, notImplemented()
}
