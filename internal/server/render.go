package server

import (
	"context"
	"net/http"
	"net/url"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/markup"
)

// renderBodies fills in body_html on the issues, comments, reviews and releases of an answer
// when the request asks for render=html (RenderParam). It runs closest to
// the handler, after authorize has found the repo; the handlers know
// nothing of it.
func (s *Server) renderBodies(f StrictHandlerFunc, _ string) StrictHandlerFunc {
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, req any) (any, error) {
		resp, err := f(ctx, w, r, req)
		if err != nil || r.URL.Query().Get("render") != "html" {
			return resp, err
		}
		repo := s.repoFrom(ctx)
		if repo == nil {
			repo = stateFrom(ctx).renderRepo
		}
		if repo == nil {
			return s.renderConversation(ctx, resp)
		}
		at := mountFrom(ctx) + "/repos/" + url.PathEscape(repo.Owner) + "/" + url.PathEscape(repo.Name)
		base := markup.Base{Owner: repo.Owner, Repo: repo.Name, Ref: repo.DefaultBranch, Raw: at + "/raw", Attachments: at + "/attachments/"}
		// Each body, and where its HTML goes.
		var bodies []string
		var into []*string
		add := func(body string, html *string) { bodies, into = append(bodies, body), append(into, html) }
		var issue *api.Issue
		var release *api.Release
		var chat *api.ChatMessage
		switch v := resp.(type) {
		case api.GetIssue200JSONResponse:
			issue = (*api.Issue)(&v)
			add(issue.Body, &issue.BodyHtml)
		case api.ListIssues200JSONResponse:
			for i := range v.Items {
				add(v.Items[i].Body, &v.Items[i].BodyHtml)
			}
		case api.ListReleases200JSONResponse:
			for i := range v.Items {
				add(v.Items[i].Body, &v.Items[i].BodyHtml)
			}
		case api.GetRelease200JSONResponse:
			release = (*api.Release)(&v)
		case api.GetLatestRelease200JSONResponse:
			release = (*api.Release)(&v)
		case api.GetReleaseByTag200JSONResponse:
			release = (*api.Release)(&v)
		case api.ListIssueComments200JSONResponse:
			for i := range v.Items {
				add(v.Items[i].Body, &v.Items[i].BodyHtml)
			}
		case api.ListPullReviews200JSONResponse:
			for i := range v.Items {
				add(v.Items[i].Body, &v.Items[i].BodyHtml)
			}
		case api.ListIssueChatMessages200JSONResponse:
			for i := range v.Items {
				add(v.Items[i].Body, &v.Items[i].BodyHtml)
			}
		case api.ListConversationMessages200JSONResponse:
			for i := range v.Items {
				add(v.Items[i].Body, &v.Items[i].BodyHtml)
			}
		case api.CreateIssueChatMessage201JSONResponse:
			chat = (*api.ChatMessage)(&v)
		case api.UpdateIssueChatMessage200JSONResponse:
			chat = (*api.ChatMessage)(&v)
		case api.CreateConversationMessage201JSONResponse:
			chat = (*api.ChatMessage)(&v)
		case api.UpdateConversationMessage200JSONResponse:
			chat = (*api.ChatMessage)(&v)
		case api.GetSecurityAdvisory200JSONResponse:
			add(v.Description, &v.DescriptionHtml)
			resp = &v
		case api.ListSecurityAdvisoryComments200JSONResponse:
			for i := range v.Items {
				add(v.Items[i].Body, &v.Items[i].BodyHtml)
			}
		case api.ListPullReviewComments200JSONResponse:
			for i := range v.Items {
				add(v.Items[i].Body, &v.Items[i].BodyHtml)
			}
		case api.ListIssueArtifacts200JSONResponse:
			addArtifacts(add, v.Items)
		case api.ListPullArtifacts200JSONResponse:
			addArtifacts(add, v.Items)
		case api.GetIssueArtifact200JSONResponse:
			addArtifact(add, &v.Artifact)
			resp = &v
		case api.GetPullArtifact200JSONResponse:
			addArtifact(add, &v.Artifact)
			resp = &v
		case api.GetIssueArtifactVersion200JSONResponse:
			addVersion(add, (*api.IssueArtifactVersion)(&v))
			resp = &v
		case api.GetPullArtifactVersion200JSONResponse:
			addVersion(add, (*api.IssueArtifactVersion)(&v))
			resp = &v
		case api.ListIssueTimeline200JSONResponse:
			for i := range v.Items {
				if v.Items[i].Kind == api.TimelineComment {
					add(v.Items[i].Comment.Body, &v.Items[i].Comment.BodyHtml)
				}
			}
		}
		if release != nil {
			add(release.Body, &release.BodyHtml)
		}
		if chat != nil {
			add(chat.Body, &chat.BodyHtml)
		}
		links, err := s.refLinks(ctx, repo, bodies)
		if err != nil {
			return nil, internalError(err)
		}
		xs := make([]markupSource, len(bodies))
		for i, b := range bodies {
			base.Links = links[i]
			xs[i] = markupSource{b, base}
		}
		html, err := s.renderAll(ctx, xs)
		if err != nil {
			return nil, internalError(err)
		}
		for i := range into {
			*into[i] = html[i]
		}
		if issue != nil {
			return api.GetIssue200JSONResponse(*issue), nil
		}
		switch v := resp.(type) {
		case *api.GetSecurityAdvisory200JSONResponse:
			return *v, nil
		case *api.GetIssueArtifact200JSONResponse:
			return *v, nil
		case *api.GetPullArtifact200JSONResponse:
			return *v, nil
		case *api.GetIssueArtifactVersion200JSONResponse:
			return *v, nil
		case *api.GetPullArtifactVersion200JSONResponse:
			return *v, nil
		}
		switch resp.(type) {
		case api.CreateIssueChatMessage201JSONResponse:
			return api.CreateIssueChatMessage201JSONResponse(*chat), nil
		case api.UpdateIssueChatMessage200JSONResponse:
			return api.UpdateIssueChatMessage200JSONResponse(*chat), nil
		case api.CreateConversationMessage201JSONResponse:
			return api.CreateConversationMessage201JSONResponse(*chat), nil
		case api.UpdateConversationMessage200JSONResponse:
			return api.UpdateConversationMessage200JSONResponse(*chat), nil
		case api.GetRelease200JSONResponse:
			return api.GetRelease200JSONResponse(*release), nil
		case api.GetLatestRelease200JSONResponse:
			return api.GetLatestRelease200JSONResponse(*release), nil
		case api.GetReleaseByTag200JSONResponse:
			return api.GetReleaseByTag200JSONResponse(*release), nil
		}
		return resp, nil
	}
}

// renderConversation renders the messages of a conversation that is no
// repo's (a channel's): Markdown with no repo to resolve paths, issue
// references or attachments against.
func (s *Server) renderConversation(ctx context.Context, resp any) (any, error) {
	var ms []*api.ChatMessage
	switch v := resp.(type) {
	case api.ListConversationMessages200JSONResponse:
		for i := range v.Items {
			ms = append(ms, &v.Items[i])
		}
	case api.CreateConversationMessage201JSONResponse:
		ms = append(ms, (*api.ChatMessage)(&v))
	case api.UpdateConversationMessage200JSONResponse:
		ms = append(ms, (*api.ChatMessage)(&v))
	default:
		return resp, nil
	}
	xs := make([]markupSource, len(ms))
	for i, m := range ms {
		// Links to /attachments/{id} are the conversation's (00201).
		xs[i] = markupSource{m.Body, markup.Base{Attachments: conversationAttachments(ctx, m.ConversationId)}}
	}
	html, err := s.renderAll(ctx, xs)
	if err != nil {
		return nil, internalError(err)
	}
	for i, m := range ms {
		m.BodyHtml = html[i]
	}
	switch resp.(type) {
	case api.CreateConversationMessage201JSONResponse:
		return api.CreateConversationMessage201JSONResponse(*ms[0]), nil
	case api.UpdateConversationMessage200JSONResponse:
		return api.UpdateConversationMessage200JSONResponse(*ms[0]), nil
	}
	return resp, nil
}

// Evidence's Markdown (generic and plan) renders as issue bodies do; an
// embedded_html body never does (decision 10), nor one hidden from the
// agent asking.
func addArtifacts(add func(string, *string), as []api.IssueArtifact) {
	for i := range as {
		addArtifact(add, &as[i])
	}
}

func addArtifact(add func(string, *string), a *api.IssueArtifact) {
	if markdownType(string(a.Type)) && !a.HiddenFromAgents {
		add(a.Body, &a.BodyHtml)
	}
}

func addVersion(add func(string, *string), v *api.IssueArtifactVersion) {
	if markdownType(string(v.Type)) && !v.HiddenFromAgents {
		add(v.Body, &v.BodyHtml)
	}
}
