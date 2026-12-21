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
		base := markup.Base{Owner: repo.Owner, Repo: repo.Name, Ref: repo.DefaultBranch,
			Raw: mountFrom(ctx) + "/repos/" + url.PathEscape(repo.Owner) + "/" + url.PathEscape(repo.Name) + "/raw"}
		html := func(body string) (string, error) { return markup.Render([]byte(body), base) }
		issue := func(i *api.Issue) error {
			h, err := html(i.Body)
			i.BodyHtml = h
			return err
		}
		comment := func(c *api.IssueComment) error {
			h, err := html(c.Body)
			c.BodyHtml = h
			return err
		}
		switch v := resp.(type) {
		case api.GetIssue200JSONResponse:
			err = issue((*api.Issue)(&v))
			resp = v
		case api.ListIssues200JSONResponse:
			for i := range v.Items {
				if err = issue(&v.Items[i]); err != nil {
					break
				}
			}
		case api.ListIssueComments200JSONResponse:
			for i := range v.Items {
				if err = comment(&v.Items[i]); err != nil {
					break
				}
			}
		case api.ListPullReviews200JSONResponse:
			for i := range v.Items {
				h, e := html(v.Items[i].Body)
				v.Items[i].BodyHtml, err = h, e
				if err != nil {
					break
				}
			}
		case api.ListPullReviewComments200JSONResponse:
			for i := range v.Items {
				h, e := html(v.Items[i].Body)
				v.Items[i].BodyHtml, err = h, e
				if err != nil {
					break
				}
			}
		case api.ListIssueTimeline200JSONResponse:
			for i := range v.Items {
				if v.Items[i].Kind == api.TimelineComment {
					if err = comment(&v.Items[i].Comment); err != nil {
						break
					}
				}
			}
		}
		if err != nil {
			return nil, internalError(err)
		}
		return resp, nil
	}
}
