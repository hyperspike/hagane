package server

import (
	"context"
	"net/http"
	"net/url"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/markup"
)

// renderBodies fills in body_html on the issues, comments and reviews of an answer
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
			return resp, nil
		}
		at := mountFrom(ctx) + "/repos/" + url.PathEscape(repo.Owner) + "/" + url.PathEscape(repo.Name)
		base := markup.Base{Owner: repo.Owner, Repo: repo.Name, Ref: repo.DefaultBranch, Raw: at + "/raw", Attachments: at + "/attachments/"}
		// Each body, and where its HTML goes.
		var bodies []string
		var into []*string
		add := func(body string, html *string) { bodies, into = append(bodies, body), append(into, html) }
		var issue *api.Issue
		switch v := resp.(type) {
		case api.GetIssue200JSONResponse:
			issue = (*api.Issue)(&v)
			add(issue.Body, &issue.BodyHtml)
		case api.ListIssues200JSONResponse:
			for i := range v.Items {
				add(v.Items[i].Body, &v.Items[i].BodyHtml)
			}
		case api.ListIssueComments200JSONResponse:
			for i := range v.Items {
				add(v.Items[i].Body, &v.Items[i].BodyHtml)
			}
		case api.ListPullReviews200JSONResponse:
			for i := range v.Items {
				add(v.Items[i].Body, &v.Items[i].BodyHtml)
			}
		case api.ListPullReviewComments200JSONResponse:
			for i := range v.Items {
				add(v.Items[i].Body, &v.Items[i].BodyHtml)
			}
		case api.ListIssueTimeline200JSONResponse:
			for i := range v.Items {
				if v.Items[i].Kind == api.TimelineComment {
					add(v.Items[i].Comment.Body, &v.Items[i].Comment.BodyHtml)
				}
			}
		}
		links, err := s.refLinks(ctx, repo, bodies)
		if err != nil {
			return nil, internalError(err)
		}
		for i, b := range bodies {
			base.Links = links[i]
			if *into[i], err = markup.Render([]byte(b), base); err != nil {
				return nil, internalError(err)
			}
		}
		if issue != nil {
			return api.GetIssue200JSONResponse(*issue), nil
		}
		return resp, nil
	}
}
