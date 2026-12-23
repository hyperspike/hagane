package server

import (
	"context"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// NumLookup finds comments and releases by the numbers Gitea's formats give
// them (00123), as the caller of a request may see them: see giteacompat.
type NumLookup struct{ s *Server }

// NumLookup is s's.
func (s *Server) NumLookup() NumLookup { return NumLookup{s} }

// as runs f in a read-only transaction as r's caller; one with no valid
// credential is anonymous, and Hagane's API refuses them after.
func (l NumLookup) as(r *http.Request, f func(ctx context.Context, qs *db.Queries) error) error {
	caller := store.Caller{ClientIP: clientIP(r)}
	if tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "); tok != "" {
		p, c, err := l.s.authenticate(r.Context(), tok)
		if err != nil {
			return err
		}
		if p != nil && (c.Kind == "token" || c.Kind == "svid") {
			caller.PrincipalID, caller.CredentialID = p.ID, c.ID
		}
	}
	tx, qs, err := l.s.store.Tx(r.Context(), caller, true)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(r.Context())) }()
	return f(r.Context(), qs)
}

// CommentByNum is the id and issue of the repo's comment numbered num, or
// "" when there is none they can see.
func (l NumLookup) CommentByNum(r *http.Request, repo string, num int64) (id string, issue int64, err error) {
	err = l.as(r, func(ctx context.Context, qs *db.Queries) error {
		row, err := qs.IssueCommentByNum(ctx, db.IssueCommentByNumParams{Num: num, Repo: uuid.MustParse(repo)})
		if store.NotFound(err) {
			return nil
		}
		id, issue = row.ID.String(), row.Number
		return err
	})
	return id, issue, err
}

// ReleaseByNum is the id of the repo's release numbered num, or "".
func (l NumLookup) ReleaseByNum(r *http.Request, repo string, num int64) (id string, err error) {
	err = l.as(r, func(ctx context.Context, qs *db.Queries) error {
		row, err := qs.ReleaseByNum(ctx, db.ReleaseByNumParams{Num: num, Repo: uuid.MustParse(repo)})
		if store.NotFound(err) {
			return nil
		}
		id = row.String()
		return err
	})
	return id, err
}
