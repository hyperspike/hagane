package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// userGitdbTimeout bounds what making a person's gitdb account may add to
// a sign-in or a git token's request.
const userGitdbTimeout = 5 * time.Second

// UserInGitdb makes the person's gitdb user and links it to Hagane's
// issuer, where that isn't done yet, as SCIM and hagane sync-gitdb-users
// do: so someone an identity provider signed in can use git straight away.
// Sign-in calls it, and asking for a git token calls it again, so an
// account gitdb couldn't make at sign-in (gitdb down) is made the moment
// git is wanted. via names what asked, for the audit record.
//
// Calling it again, or twice at once, is safe: gitdb's CreateUser finds
// a user it already has, linking again is a no-op, and Hagane records the
// gitdb id only where it has none (hagane_user_set_gitdb), auditing only
// what changed. Bots, agents, deleted people and a gitdb that can't make
// users (FakeGit without users) are skipped.
func (s *Server) UserInGitdb(ctx context.Context, id uuid.UUID, via string) error {
	gu, ok := s.git.(gitUsers)
	if !ok || s.issuer == nil {
		return nil
	}
	iss := s.issuer.URL()
	q := s.store.Queries()
	row, err := q.UserGitdb(ctx, id)
	if store.NotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if row.GitdbID != 0 && row.GitdbIssuer == iss {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), userGitdbTimeout)
	defer cancel()
	name, gid := strings.ToLower(row.Login), row.GitdbID
	if gid == 0 {
		if gid, name, err = gu.ProvisionUser(ctx, row.Login); err != nil {
			var pr *Problem
			if errors.As(err, &pr) && pr.Status == 404 {
				// gitdb has a plain org by this name (one made before a
				// personal repo made its user): it won't take the user.
				return fmt.Errorf("gitdb holds %s as an org, not a user: rename or remove that org, then sign in again: %w", row.Login, err)
			}
			return fmt.Errorf("make %s's gitdb user: %w", row.Login, err)
		}
		if _, err := q.UserSetGitdb(ctx, db.UserSetGitdbParams{ID: id, GitdbID: gid, Via: via, At: s.now()}); err != nil {
			return fmt.Errorf("record %s's gitdb user: %w", row.Login, err)
		}
	}
	if err := gu.LinkIdentity(ctx, name, iss, id.String()); err != nil {
		return fmt.Errorf("link %s's gitdb user: %w", row.Login, err)
	}
	if _, err := q.UserSetGitdb(ctx, db.UserSetGitdbParams{ID: id, Issuer: iss, Via: via, At: s.now()}); err != nil {
		return fmt.Errorf("record %s's gitdb link: %w", row.Login, err)
	}
	return nil
}
