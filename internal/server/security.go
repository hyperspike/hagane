package server

import (
	"context"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/signals"
)

// Freezing (security-signals.md §5.2): a frozen credential, or a frozen
// principal's, still authenticates over the API so that it can be told why
// it's refused. A frozen person's session reaches only these operations:
// who they are, their security page, the appeal, and signing out.
var frozenAllowed = map[string]bool{
	"GetAuthenticatedUser":   true,
	"GetMySecurity":          true,
	"ListMySecurityFindings": true,
	"CreateSecurityAppeal":   true,
	"ListMySightings":        true,
	"ListUserSessions":       true,
	"RevokeUserSession":      true,
}

// frozenProblem is the refusal of a frozen caller.
func frozenProblem(p *Principal) *Problem {
	var what string
	switch p.Frozen {
	case "credential":
		what = "This credential is frozen"
	case "human":
		what = "The person this agent acts for is frozen"
	default:
		what = "Your account is frozen"
	}
	detail := what + " in this enterprise"
	if p.FrozenReason != "" {
		detail += ": " + strings.TrimSuffix(p.FrozenReason, ".")
	}
	detail += ". Your security page (/settings/security) says more, and how to appeal; the enterprise's owners can lift it."
	return problem(http.StatusForbidden, "frozen", detail)
}

// auditSignals records, once the request commits, the signals detection
// reads from audited writes (security-signals.md §4.3): repos made, made
// public or sent out of their org, and credentials added.
func (s *Server) auditSignals(ctx context.Context, r *http.Request, event string, st *requestState) {
	if s.signals == nil {
		return
	}
	var out []func()
	for _, ev := range st.events {
		if ev.repo == nil {
			continue
		}
		repo := &repoRow{ID: ev.repo.String(), OrgID: ev.org.String()}
		switch ev.typ {
		case "repo.created":
			out = append(out, s.derived(ctx, r, signals.RepoCreated, repo, nil))
		case "repo.visibility_changed":
			if rp, _ := ev.payload["repo"].(map[string]any); rp != nil && rp["visibility"] == "public" {
				out = append(out, s.derived(ctx, r, signals.RepoExposed, repo, map[string]any{"how": "visibility"}))
			}
		}
	}
	switch event {
	case "repo.transfer.started":
		if repo, ok := ctx.Value(repoKey).(*repoRow); ok {
			out = append(out, s.derived(ctx, r, signals.RepoExposed, repo, map[string]any{"how": "transfer"}))
		}
	case "user.token.created", "bot.token.created", "agent.token.created", "user.sshkey.added", "user.key.added", "repo.deploykey.added":
		d := map[string]any{"kind": credentialKindOf(event), "event": event}
		for _, k := range []string{"token_id", "key_id"} {
			if v, ok := st.detail[k]; ok {
				if id, err := uuid.Parse(anyString(v)); err == nil && (k == "token_id" || event == "user.sshkey.added") {
					d["created_id"] = id.String()
				}
			}
		}
		var repo *repoRow
		if event == "repo.deploykey.added" {
			repo, _ = ctx.Value(repoKey).(*repoRow)
		}
		out = append(out, s.derived(ctx, r, signals.CredentialCreated, repo, d))
	}
	for _, f := range out {
		afterCommit(ctx, f)
	}
}

func credentialKindOf(event string) string {
	switch event {
	case "user.sshkey.added":
		return "ssh_key"
	case "user.key.added":
		return "signing_key"
	case "repo.deploykey.added":
		return "deploy_key"
	}
	return "token"
}

// derived is a signal about the request, recorded when called.
func (s *Server) derived(ctx context.Context, r *http.Request, class string, repo *repoRow, detail map[string]any) func() {
	return func() {
		if repo != nil && repo.Enterprise == "" {
			if p := principalFrom(ctx); p != nil {
				repo.Enterprise = p.Enterprise
			}
		}
		if detail == nil {
			detail = map[string]any{}
		}
		s.signal(context.WithoutCancel(ctx), r, class, repo, detail)
	}
}

func anyString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case uuid.UUID:
		return x.String()
	case interface{ String() string }:
		return x.String()
	}
	return ""
}
