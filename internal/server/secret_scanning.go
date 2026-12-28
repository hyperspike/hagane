package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/hyperspike/hagane/internal/api"
)

// Secret scanning is gitdb's (its design §11.9): it scans every push,
// refuses a credential unless its pusher bypasses it, and keeps the
// findings; the policy hook adds Hagane's own tokens. These handlers show
// and set what gitdb has for a repo.

// SecretFinding is one of gitdb's findings. It never holds the secret.
type SecretFinding struct {
	ID                                  int64
	Rule, Category, Path                string
	Line                                int
	Commit, State, BypassReason, Pusher string
	Created                             time.Time
}

// BypassApproval is a single-use approval for one push past the scan.
type BypassApproval struct {
	ID, PushOption string
	Expires        time.Time
}

// ErrFindingClosed is a finding that can't be closed: it is already, or
// it was blocked.
var ErrFindingClosed = errors.New("server: the finding is closed")

// ProtectionRefused is gitdb refusing a protection level, saying why.
func ProtectionRefused(why string) error {
	return problem(http.StatusConflict, "protection_refused", "gitdb refused that level: "+why+".")
}

// gitSecrets is what secret scanning needs of gitdb, by gitdb's repo id.
type gitSecrets interface {
	RepoProtection(ctx context.Context, repo int64) (string, error)
	SetRepoProtection(ctx context.Context, repo int64, level string) (string, error)
	SecretFindings(ctx context.Context, repo int64, state string) ([]SecretFinding, error)
	ResolveSecretFinding(ctx context.Context, repo, id int64, state string) error
	CreateBypassApproval(ctx context.Context, repo int64, note string, ttl time.Duration) (BypassApproval, error)
}

// secretsRepo is the request's repo's gitdb id, and gitdb's secret
// scanning, or why there's neither.
func (s *Server) secretsRepo(ctx context.Context) (int64, gitSecrets, error) {
	r := s.repoFrom(ctx)
	if r.GitdbID == 0 {
		return 0, nil, problem(http.StatusConflict, "not_in_gitdb", "This repository isn't in gitdb yet.")
	}
	g, ok := s.git.(gitSecrets)
	if !ok {
		return 0, nil, problem(http.StatusServiceUnavailable, "not_configured", "This Hagane's gitdb has no secret scanning.")
	}
	return r.GitdbID, g, nil
}

func (s *Server) GetSecretScanning(ctx context.Context, _ api.GetSecretScanningRequestObject) (api.GetSecretScanningResponseObject, error) {
	id, g, err := s.secretsRepo(ctx)
	if err != nil {
		return nil, err
	}
	level, err := g.RepoProtection(ctx, id)
	if err != nil {
		return nil, err
	}
	return api.GetSecretScanning200JSONResponse{ProtectionLevel: protectionAPI(level)}, nil
}

// protectionAPI is gitdb's level as the API has it: regulated, which
// Hagane doesn't set, shows as restricted, which it includes.
func protectionAPI(level string) api.SecretScanningProtectionLevel {
	if level == "standard" || level == "" {
		return api.ProtectionStandard
	}
	return api.ProtectionRestricted
}

func (s *Server) SetSecretScanning(ctx context.Context, req api.SetSecretScanningRequestObject) (api.SetSecretScanningResponseObject, error) {
	id, g, err := s.secretsRepo(ctx)
	if err != nil {
		return nil, err
	}
	want := string(req.Body.ProtectionLevel)
	if want != "standard" && want != "restricted" {
		return nil, invalid("protection_level", "standard or restricted")
	}
	was, err := g.RepoProtection(ctx, id)
	if err != nil {
		return nil, err
	}
	if was == "regulated" {
		return nil, problem(http.StatusConflict, "protection_refused", "This repository is regulated: only gitdb's operators change that.")
	}
	level, err := g.SetRepoProtection(ctx, id, want)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource = "repo:" + s.repoFrom(ctx).ID
	st.detail = map[string]any{"protection_level": level, "was": was}
	return api.SetSecretScanning200JSONResponse{ProtectionLevel: protectionAPI(level)}, nil
}

func (s *Server) ListSecretFindings(ctx context.Context, req api.ListSecretFindingsRequestObject) (api.ListSecretFindingsResponseObject, error) {
	id, g, err := s.secretsRepo(ctx)
	if err != nil {
		return nil, err
	}
	fs, err := g.SecretFindings(ctx, id, string(req.Params.State))
	if err != nil {
		return nil, err
	}
	out := api.SecretFindingList{Items: make([]api.SecretFinding, len(fs))}
	for i, f := range fs {
		out.Items[i] = api.SecretFinding{Id: f.ID, Rule: f.Rule, Category: api.SecretFindingCategory(f.Category), Path: f.Path,
			Line: f.Line, Commit: f.Commit, State: api.SecretFindingState(f.State), BypassReason: f.BypassReason,
			Pusher: strings.TrimSpace(f.Pusher), CreatedAt: f.Created}
	}
	return api.ListSecretFindings200JSONResponse(out), nil
}

func (s *Server) ResolveSecretFinding(ctx context.Context, req api.ResolveSecretFindingRequestObject) (api.ResolveSecretFindingResponseObject, error) {
	id, g, err := s.secretsRepo(ctx)
	if err != nil {
		return nil, err
	}
	switch err := g.ResolveSecretFinding(ctx, id, req.FindingId, string(req.Body.State)); {
	case errors.Is(err, ErrFindingClosed):
		return nil, problem(http.StatusConflict, "finding_closed", "Only an open or bypassed finding closes.")
	case err != nil:
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource = "repo:" + s.repoFrom(ctx).ID
	st.detail = map[string]any{"finding": req.FindingId, "state": req.Body.State}
	s.vulnDirty(ctx, s.repoFrom(ctx).ID)
	return api.ResolveSecretFinding204Response{}, nil
}

func (s *Server) CreateBypassApproval(ctx context.Context, req api.CreateBypassApprovalRequestObject) (api.CreateBypassApprovalResponseObject, error) {
	id, g, err := s.secretsRepo(ctx)
	if err != nil {
		return nil, err
	}
	ttl := 24 * time.Hour
	if req.Body.ExpiresIn != 0 {
		ttl = time.Duration(req.Body.ExpiresIn) * time.Second
	}
	a, err := g.CreateBypassApproval(ctx, id, strings.TrimSpace(req.Body.Note), ttl)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource = "repo:" + s.repoFrom(ctx).ID
	st.detail = map[string]any{"approval": a.ID, "expires_at": a.Expires}
	return api.CreateBypassApproval201JSONResponse{Id: a.ID, PushOption: a.PushOption, ExpiresAt: a.Expires}, nil
}
