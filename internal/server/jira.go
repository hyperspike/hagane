package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/jira"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Jira's development panel (docs/design/everyday.md, D12, 00276): the
// commits, branches and pull requests of an org's repos that name Jira
// issues go to its Jira Cloud site, from the event outbox, by a worker
// that keeps its place per connection.

const (
	jiraBatch = 200
	jiraLease = 5 * time.Minute
)

func jiraAAD(org uuid.UUID) string { return secrets.AAD("jira_connections", "secret", org.String()) }

// jiraTokens are access tokens by org, kept until a minute before they end.
type jiraTokens struct {
	mu sync.Mutex
	m  map[uuid.UUID]jiraToken
}

type jiraToken struct {
	client, token string
	until         time.Time
}

func (s *Server) orgJira(ctx context.Context, oid uuid.UUID) (api.OrgJira, error) {
	rows, err := q(ctx).OrgJira(ctx, oid)
	if err != nil || len(rows) == 0 {
		return api.OrgJira{}, err
	}
	j := rows[0]
	out := api.OrgJira{Connected: true, SiteUrl: j.SiteUrl, CloudId: j.CloudID, ClientId: j.ClientID, CreatedAt: j.CreatedAt, LastError: j.LastError}
	if j.LastAt != nil {
		out.LastAt = *j.LastAt
	}
	if j.LastStatus != nil {
		out.LastStatus = api.OrgJiraLastStatus(*j.LastStatus)
	}
	if j.CreatedBy != nil {
		by, err := refs(ctx, []uuid.UUID{*j.CreatedBy})
		if err != nil {
			return out, err
		}
		out.CreatedBy = refOf(by, j.CreatedBy)
	}
	return out, nil
}

func (s *Server) GetOrgJira(ctx context.Context, req api.GetOrgJiraRequestObject) (api.GetOrgJiraResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	out, err := s.orgJira(ctx, oid)
	if err != nil {
		return nil, internalError(err)
	}
	return api.GetOrgJira200JSONResponse(out), nil
}

func (s *Server) SetOrgJira(ctx context.Context, req api.SetOrgJiraRequestObject) (api.SetOrgJiraResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	b := req.Body
	u, err := url.Parse(strings.TrimSpace(b.SiteUrl))
	if err != nil || u.Host == "" || u.Scheme != "https" && !(u.Scheme == "http" && s.imports.Insecure) {
		return nil, invalid("site_url", "your Jira site, such as https://acme.atlassian.net")
	}
	site := u.Scheme + "://" + u.Host
	c := s.jiraClient()
	cloud, err := c.CloudID(ctx, site)
	if err != nil {
		return nil, invalid("site_url", "it didn't answer as a Jira Cloud site: "+err.Error())
	}
	id, secret := strings.TrimSpace(b.ClientId), strings.TrimSpace(b.ClientSecret)
	if _, _, err := c.Token(ctx, id, secret); err != nil {
		return nil, invalid("client_secret", "Atlassian didn't take the pair: "+err.Error())
	}
	sealed, err := s.seal.Seal(ctx, secret, jiraAAD(oid))
	if errors.Is(err, secrets.ErrNoStore) {
		return nil, problem(http.StatusServiceUnavailable, "no_secret_store", "This server has no secret store to keep the secret in (HAGANE_BAO_ADDR).")
	}
	if err != nil {
		return nil, problem(http.StatusServiceUnavailable, "secret_store_unavailable", "The secret store didn't answer. Try again.")
	}
	if err := q(ctx).SaveJira(ctx, db.SaveJiraParams{OrgID: oid, SiteUrl: site, CloudID: cloud, ClientID: id, Secret: sealed, At: s.now()}); err != nil {
		return nil, internalError(err)
	}
	s.jiraTok.mu.Lock()
	delete(s.jiraTok.m, oid)
	s.jiraTok.mu.Unlock()
	st := stateFrom(ctx)
	st.orgID, st.resource, st.detail = oid, "org:"+oid.String(), map[string]any{"site_url": site, "client_id": id}
	out, err := s.orgJira(ctx, oid)
	if err != nil {
		return nil, internalError(err)
	}
	return api.SetOrgJira200JSONResponse(out), nil
}

func (s *Server) DisconnectOrgJira(ctx context.Context, req api.DisconnectOrgJiraRequestObject) (api.DisconnectOrgJiraResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	n, err := q(ctx).DeleteJira(ctx, oid)
	if err != nil {
		return nil, internalError(err)
	}
	if n == 0 {
		return nil, problem(http.StatusNotFound, "not_found", "The organization has no Jira site.")
	}
	st := stateFrom(ctx)
	st.orgID, st.resource = oid, "org:"+oid.String()
	return api.DisconnectOrgJira204Response{}, nil
}

func (s *Server) jiraClient() jira.Client {
	c := s.jira
	if c.HTTP == nil {
		c.HTTP = s.imports.HTTP
	}
	c.Now = s.now
	return c
}

// RunJira sends what is due to Jira, every so often, until ctx ends.
func (s *Server) RunJira(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := metrics.Run(ctx, "jira", s.Jira); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "jira", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Jira sends each connection due what has happened since it was last
// sent anything.
func (s *Server) Jira(ctx context.Context) error {
	lease, now := uuid.New(), s.now()
	var due []db.JiraClaimRow
	if err := s.serviceTx(ctx, func(qs *db.Queries) (err error) {
		due, err = qs.JiraClaim(ctx, db.JiraClaimParams{Now: now, Until: now.Add(jiraLease), Lease: lease, Lim: 20})
		return err
	}); err != nil {
		return err
	}
	for _, c := range due {
		upto, err := s.jiraSend(ctx, c)
		status, why, next := "ok", "", s.now().Add(time.Minute)
		if err != nil {
			status, why = "failed", err.Error()
			next = s.now().Add(min(time.Minute<<min(c.Failures+1, 10), 6*time.Hour))
			slog.WarnContext(ctx, "jira: sending", "org", c.OrgID, "err", err)
		}
		if err := s.serviceTx(ctx, func(qs *db.Queries) error {
			_, err := qs.JiraDone(ctx, db.JiraDoneParams{OrgID: c.OrgID, Lease: lease, Upto: upto, At: s.now(), Status: status, Error: why, Next: next})
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// jiraSend sends one connection a batch of events, and says how far it got.
func (s *Server) jiraSend(ctx context.Context, c db.JiraClaimRow) (int64, error) {
	var evs []db.JiraEventsRow
	if err := s.serviceTx(ctx, func(qs *db.Queries) (err error) {
		evs, err = qs.JiraEvents(ctx, db.JiraEventsParams{OrgID: c.OrgID, After: c.Seq, Lim: jiraBatch})
		return err
	}); err != nil {
		return c.Seq, err
	}
	if len(evs) == 0 {
		return c.Seq, nil
	}
	upto := evs[len(evs)-1].Seq
	repos := s.jiraRepos(evs)
	if len(repos) == 0 {
		return upto, nil // nothing named a Jira issue
	}
	tok, err := s.jiraTokenFor(ctx, c)
	if err != nil {
		return c.Seq, err
	}
	if err := s.jiraClient().Submit(ctx, tok, c.CloudID, repos); err != nil {
		return c.Seq, err
	}
	return upto, nil
}

func (s *Server) jiraTokenFor(ctx context.Context, c db.JiraClaimRow) (string, error) {
	s.jiraTok.mu.Lock()
	t, ok := s.jiraTok.m[c.OrgID]
	s.jiraTok.mu.Unlock()
	if ok && t.client == c.ClientID && s.now().Before(t.until.Add(-time.Minute)) {
		return t.token, nil
	}
	secret, err := s.seal.Open(ctx, c.Secret, jiraAAD(c.OrgID))
	if err != nil {
		return "", fmt.Errorf("opening the secret: %w", err)
	}
	tok, until, err := s.jiraClient().Token(ctx, c.ClientID, secret)
	if err != nil {
		return "", err
	}
	s.jiraTok.mu.Lock()
	if s.jiraTok.m == nil {
		s.jiraTok.m = map[uuid.UUID]jiraToken{}
	}
	s.jiraTok.m[c.OrgID] = jiraToken{client: c.ClientID, token: tok, until: until}
	s.jiraTok.mu.Unlock()
	return tok, nil
}

// jiraRepos are the events as development information: what names a
// Jira issue, by repo, the latest of each entity winning.
func (s *Server) jiraRepos(evs []db.JiraEventsRow) []jira.Repository {
	type acc struct {
		r        jira.Repository
		commits  map[string]int
		branches map[string]int
		pulls    map[string]int
	}
	byRepo := map[uuid.UUID]*acc{}
	var order []uuid.UUID
	get := func(e db.JiraEventsRow) *acc {
		a, ok := byRepo[e.RepoID]
		if !ok {
			a = &acc{r: jira.Repository{ID: e.RepoID.String(), Name: e.RepoFullName, URL: s.baseURL + "/" + e.RepoFullName},
				commits: map[string]int{}, branches: map[string]int{}, pulls: map[string]int{}}
			byRepo[e.RepoID] = a
			order = append(order, e.RepoID)
		}
		a.r.UpdateSequenceID = e.Seq
		return a
	}
	for _, e := range evs {
		var p struct {
			Ref     string
			After   string
			Commits []struct {
				ID, Message string
				Timestamp   time.Time
				Author      struct{ Name, Email string }
			}
			Pull  *api.Pull
			Issue *api.Issue // a pull request's event may carry its issue part apart
		}
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			continue
		}
		page := s.baseURL + "/" + e.RepoFullName
		family, action, _ := strings.Cut(e.Type, ".")
		switch family {
		case "push":
			branch, ok := strings.CutPrefix(p.Ref, "refs/heads/")
			if !ok {
				continue
			}
			var head *jira.Commit
			for _, c := range p.Commits {
				jc := jira.Commit{ID: c.ID, IssueKeys: jira.Keys(c.Message), UpdateSequenceID: e.Seq, Hash: c.ID, DisplayID: short(c.ID),
					Message: c.Message, Author: jira.Author{Name: c.Author.Name, Email: c.Author.Email}, URL: page + "/commit/" + c.ID,
					AuthorTimestamp: c.Timestamp.UTC().Format(time.RFC3339)}
				if c.ID == p.After {
					head = &jc
				}
				if len(jc.IssueKeys) == 0 {
					continue
				}
				a := get(e)
				if i, ok := a.commits[c.ID]; ok {
					a.r.Commits[i] = jc
				} else {
					a.commits[c.ID] = len(a.r.Commits)
					a.r.Commits = append(a.r.Commits, jc)
				}
			}
			keys := jira.Keys(branch)
			if len(keys) == 0 || p.After == "" {
				continue
			}
			last := jira.Commit{ID: p.After, Hash: p.After, DisplayID: short(p.After), URL: page + "/commit/" + p.After, IssueKeys: []string{},
				AuthorTimestamp: e.At.UTC().Format(time.RFC3339), Author: jira.Author{Name: e.ActorLogin}}
			if head != nil {
				last = *head
				if last.IssueKeys == nil {
					last.IssueKeys = []string{}
				}
			}
			b := jira.Branch{ID: branch, IssueKeys: keys, UpdateSequenceID: e.Seq, Name: branch, LastCommit: last,
				CreatePullRequestURL: page + "/compare?head=" + url.QueryEscape(branch), URL: page + "/tree/" + url.PathEscape(branch)}
			a := get(e)
			if i, ok := a.branches[branch]; ok {
				a.r.Branches[i] = b
			} else {
				a.branches[branch] = len(a.r.Branches)
				a.r.Branches = append(a.r.Branches, b)
			}
		case "pull":
			if p.Pull == nil {
				continue
			}
			pl := p.Pull
			if pl.Issue.Title == "" && p.Issue != nil {
				pl.Issue = *p.Issue
			}
			keys := jira.Keys(pl.Issue.Title, pl.Head.Ref)
			if i, ok := byRepo[e.RepoID]; ok && len(keys) == 0 {
				if k, ok := i.pulls[fmt.Sprint(pl.Number)]; ok {
					keys = i.r.PullRequests[k].IssueKeys
				}
			}
			if len(keys) == 0 {
				continue
			}
			status := "OPEN"
			switch {
			case pl.Merged || action == "merged":
				status = "MERGED"
			case pl.Issue.State == api.Closed || action == "closed":
				status = "DECLINED"
			case pl.Draft:
				status = "DRAFT"
			}
			id := fmt.Sprint(pl.Number)
			jp := jira.PullRequest{ID: id, IssueKeys: keys, UpdateSequenceID: e.Seq, Status: status, Title: pl.Issue.Title,
				Author: jira.Author{Name: pl.Issue.Author.Login}, CommentCount: pl.Issue.Comments, SourceBranch: pl.Head.Ref,
				DestinationBranch: pl.Base.Ref, LastUpdate: e.At.UTC().Format(time.RFC3339), URL: fmt.Sprintf("%s/pulls/%d", page, pl.Number),
				DisplayID: "#" + id}
			a := get(e)
			if i, ok := a.pulls[id]; ok {
				// A later event may carry less of it (synchronize: its head).
				if was := a.r.PullRequests[i]; jp.Title == "" {
					jp.Title, jp.Author, jp.CommentCount = was.Title, was.Author, was.CommentCount
				}
				a.r.PullRequests[i] = jp
			} else {
				a.pulls[id] = len(a.r.PullRequests)
				a.r.PullRequests = append(a.r.PullRequests, jp)
			}
		}
	}
	out := make([]jira.Repository, 0, len(order))
	for _, id := range order {
		out = append(out, byRepo[id].r)
	}
	return out
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
