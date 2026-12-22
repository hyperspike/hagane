package portal

import (
	"context"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
)

// A portal session is not tied to one organization: the person switches
// between theirs, and each request acts in the session's current one
// (docs/decisions/portal-admin.md, "Credentials belong to one
// organization"). The database binds the request to it like any other
// credential's.

// Org is one organization the signed-in person belongs to.
type Org struct {
	ID     uuid.UUID
	Path   string
	Name   string
	Status string
	Handle string
}

// myOrgs lists the principal's memberships, any status.
func (p *Portal) myOrgs(ctx context.Context, principal uuid.UUID) ([]Org, error) {
	var out []Org
	err := postgres.WithActorReadTx(ctx, p.o.Pool, postgres.Actor{ID: principal}, func(tx postgres.Tx) error {
		rows, err := tx.Q.MyOrgs(ctx)
		for _, r := range rows {
			out = append(out, Org{ID: r.OrgID, Path: r.Path, Name: r.Name, Status: r.Status, Handle: r.Handle})
		}
		return err
	})
	return out, err
}

// sessionOrg returns the organization a session acts in: its current one
// while the person is still an active member there, else their only
// active organization (recorded on the session), else uuid.Nil, which
// reaches nothing until they choose.
func (p *Portal) sessionOrg(ctx context.Context, sess Session) uuid.UUID {
	orgs, err := p.myOrgs(ctx, sess.Principal)
	if err != nil {
		p.log.Error("organizations", "err", err)
		return uuid.Nil
	}
	var active []uuid.UUID
	for _, o := range orgs {
		if o.Status != "active" {
			continue
		}
		if o.ID == sess.OrgID {
			return o.ID
		}
		active = append(active, o.ID)
	}
	org := uuid.Nil
	if len(active) == 1 {
		org = active[0]
	}
	if org != sess.OrgID {
		if err := p.sess.setOrg(ctx, sess.Hash, org); err != nil {
			p.log.Error("session organization", "err", err)
		}
	}
	return org
}

// switchOrg makes org (a root path or id) the session's current
// organization. The person must be an active member of it.
func (p *Portal) switchOrg(ctx context.Context, sess Session, ref string) (Org, error) {
	orgs, err := p.myOrgs(ctx, sess.Principal)
	if err != nil {
		return Org{}, err
	}
	for _, o := range orgs {
		if o.Status == "active" && (o.Path == ref || o.ID.String() == ref) {
			if err := p.sess.setOrg(ctx, sess.Hash, o.ID); err != nil {
				return Org{}, err
			}
			return o, nil
		}
	}
	return Org{}, memory.ErrNotFound
}

