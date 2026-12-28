package server

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// A scaler's bot token rotates itself (docs/design/runner-autoscaling.md,
// "Rotating the scaler's credential"): the scaler swaps it for a new one
// well before it expires, stores the new one, then revokes the old. The
// old one keeps working for scalerTokenOverlap in case the scaler never
// gets that far.

const (
	scalerTokenOverlap = time.Hour
	scalerTokenMin     = time.Hour
)

// scalerHome is the home whose token policies a scope's scaler token is
// made under: the org's, a repo's org's.
func scalerHome(l layer) home {
	h := home{eid: l.eid, oid: l.repoOrg, org: l.source}
	if l.oid != nil {
		h.oid = *l.oid
	}
	return h
}

// policyMaxLife is the longest a bot's token may live under h's token
// policies, at most botTokenMax.
func policyMaxLife(ctx context.Context, h home) (time.Duration, error) {
	arg := db.TokenPolicyForParams{EnterpriseID: h.eid}
	if h.oid != uuid.Nil {
		arg.OrgID = &h.oid
	}
	rows, err := q(ctx).TokenPolicyFor(ctx, arg)
	if err != nil {
		return 0, internalError(err)
	}
	most := botTokenMax
	for _, r := range rows {
		if r.Workloads && r.MaxLifetimeDays > 0 {
			most = min(most, time.Duration(r.MaxLifetimeDays)*24*time.Hour)
		}
	}
	return most, nil
}

func scopeArgs(l layer) (org, repo *uuid.UUID) {
	if l.rid != nil {
		return nil, l.rid
	}
	return l.oid, nil
}

func (s *Server) rotateScalerToken(ctx context.Context, l layer, body *api.RotateScalerToken) (api.RotatedScalerToken, error) {
	now := s.now()
	org, repo := scopeArgs(l)
	cur, err := q(ctx).ScalerToken(ctx, db.ScalerTokenParams{Org: org, Repo: repo, At: now})
	if store.NotFound(err) {
		return api.RotatedScalerToken{}, problem(http.StatusConflict, "not_rotatable",
			"Only a bot's token rotates itself; mint the bot a new token instead.")
	}
	if err != nil {
		return api.RotatedScalerToken{}, internalError(err)
	}
	h := scalerHome(l)
	life := time.Duration(cur.LifetimeSeconds) * time.Second
	if body != nil && body.ExpiresIn != 0 {
		life = time.Duration(body.ExpiresIn) * time.Second
	}
	most, err := policyMaxLife(ctx, h)
	if err != nil {
		return api.RotatedScalerToken{}, err
	}
	life = max(min(life, most), scalerTokenMin)
	if err := meetsTokenPolicy(ctx, h, "bot", life, cur.Permissions); err != nil {
		return api.RotatedScalerToken{}, err
	}
	secret, err := newTokenSecret("bot")
	if err != nil {
		return api.RotatedScalerToken{}, err
	}
	expires := now.Add(life)
	r, err := q(ctx).RotateScalerToken(ctx, db.RotateScalerTokenParams{Org: org, Repo: repo, TokenHash: hashSecret(secret),
		Expires: expires, OverlapUntil: now.Add(scalerTokenOverlap), At: now})
	if err != nil {
		return api.RotatedScalerToken{}, internalError(err)
	}
	switch r.Outcome {
	case "rotated":
	case "superseded":
		return api.RotatedScalerToken{}, problem(http.StatusConflict, "superseded",
			"This token was rotated and its successor is in use; use the successor.")
	default:
		return api.RotatedScalerToken{}, problem(http.StatusConflict, "not_rotatable",
			"Only a bot's token rotates itself; mint the bot a new token instead.")
	}
	names, err := repoNames(ctx, h, cur.RepoIds)
	if err != nil {
		return api.RotatedScalerToken{}, err
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + principalFrom(ctx).ID
	st.detail = map[string]any{"token_id": r.NewID.String(), "previous_token_id": r.OldID.String(), "expires_at": expires,
		"previous_expires_at": r.OldExpiresAt, "scope": l.level}
	out := api.RotatedScalerToken{Id: r.NewID, Name: cur.Name, Token: secret, Permissions: cur.Permissions, Repositories: names,
		ExpiresAt: expires, PreviousId: r.OldID, PreviousExpiresAt: r.OldExpiresAt}
	if r.Replaced != uuid.Nil {
		out.ReplacedId = r.Replaced
		st.detail["replaced_token_id"] = r.Replaced.String()
	}
	return out, nil
}

func (s *Server) revokeScalerPreviousToken(ctx context.Context, l layer) error {
	org, repo := scopeArgs(l)
	id, err := q(ctx).RevokeRotatedToken(ctx, db.RevokeRotatedTokenParams{Org: org, Repo: repo, At: s.now()})
	if err != nil {
		return internalError(err)
	}
	if id == uuid.Nil {
		return problem(http.StatusNotFound, "not_found", "Your token wasn't rotated from one that still works.")
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + principalFrom(ctx).ID
	st.detail = map[string]any{"token_id": id.String(), "successor_token_id": credentialFrom(ctx).ID, "reason": "rotated",
		"scope": l.level}
	return nil
}

func (s *Server) RotateOrgScalerToken(ctx context.Context, req api.RotateOrgScalerTokenRequestObject) (api.RotateOrgScalerTokenResponseObject, error) {
	l, err := orgLayer(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	t, err := s.rotateScalerToken(ctx, l, req.Body)
	if err != nil {
		return nil, err
	}
	return api.RotateOrgScalerToken201JSONResponse(t), nil
}

func (s *Server) RotateRepoScalerToken(ctx context.Context, req api.RotateRepoScalerTokenRequestObject) (api.RotateRepoScalerTokenResponseObject, error) {
	t, err := s.rotateScalerToken(ctx, s.repoLayer(ctx), req.Body)
	if err != nil {
		return nil, err
	}
	return api.RotateRepoScalerToken201JSONResponse(t), nil
}

func (s *Server) RevokeOrgScalerPreviousToken(ctx context.Context, req api.RevokeOrgScalerPreviousTokenRequestObject) (api.RevokeOrgScalerPreviousTokenResponseObject, error) {
	l, err := orgLayer(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if err := s.revokeScalerPreviousToken(ctx, l); err != nil {
		return nil, err
	}
	return api.RevokeOrgScalerPreviousToken204Response{}, nil
}

func (s *Server) RevokeRepoScalerPreviousToken(ctx context.Context, req api.RevokeRepoScalerPreviousTokenRequestObject) (api.RevokeRepoScalerPreviousTokenResponseObject, error) {
	if err := s.revokeScalerPreviousToken(ctx, s.repoLayer(ctx)); err != nil {
		return nil, err
	}
	return api.RevokeRepoScalerPreviousToken204Response{}, nil
}
