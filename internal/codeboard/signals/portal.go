package signals

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/agents"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// MaxDeliveryRows bounds one page of delivery status.
const MaxDeliveryRows = 200

// Delivery is the status of one signal delivered to one of the caller's
// own agents, as the portal shows it: who sent it, where, to which agent,
// and whether that agent acknowledged it. It never carries the subject or
// the body, which only the recipient agent and the sender can read
// (docs/decisions/client-identity.md).
type Delivery struct {
	SignalID    uuid.UUID
	Seq         int64
	Scope       string
	AgentID     uuid.UUID
	Agent       string // the recipient's handle, @person/agent-serial
	ToKind      string // agent, session, principal or scope
	ToSession   bool   // addressed to one session of the agent
	From        Sender
	DeliveredAt time.Time
	AckedAt     *time.Time
	ExpiresAt   time.Time
}

// DeliveryQuery selects delivery status. After > 0 lists deliveries after
// that cursor, oldest first; otherwise the newest are listed, before
// Before when it is positive.
type DeliveryQuery struct {
	After  int64
	Before int64
	Limit  int
}

// Deliveries returns the delivery status of the caller's own agents. It
// answers only a signed-in browser session with no agent acting: a
// personal access token is what all of a person's agents hold, and an
// agent credential must not see its siblings' traffic. The database
// function checks the same (migration 00026) and filters by scope access.
func (s *Service) Deliveries(ctx context.Context, p memory.Principal, q DeliveryQuery) ([]Delivery, error) {
	if p.AuthMethod != memory.AuthPortal || p.AgentID != uuid.Nil {
		return nil, memory.ErrForbidden
	}
	if q.Limit <= 0 || q.Limit > MaxDeliveryRows {
		q.Limit = 50
	}
	var out []Delivery
	err := postgres.WithActorReadTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		rows, err := tx.Q.PortalDeliveries(ctx, db.PortalDeliveriesParams{AfterSeq: max(q.After, 0),
			BeforeSeq: max(q.Before, 0), MaxRows: int32(q.Limit)})
		if err != nil {
			return err
		}
		out = make([]Delivery, 0, len(rows))
		for _, r := range rows {
			out = append(out, deliveryFromRow(r))
		}
		return nil
	})
	return out, err
}

func deliveryFromRow(r db.PortalDeliveriesRow) Delivery {
	d := Delivery{SignalID: r.SignalID, Seq: r.Seq, Scope: r.ScopePath, AgentID: r.AgentID,
		Agent: agents.Handle(r.PrincipalHandle, r.AgentName, r.AgentSerial), ToKind: r.TargetKind,
		ToSession: r.ToSession, DeliveredAt: r.DeliveredAt, ExpiresAt: r.ExpiresAt}
	if r.Acked {
		at := r.AckedAt
		d.AckedAt = &at
	}
	d.From = Sender{Name: r.SenderName}
	if r.SenderHandle != "" {
		d.From.Person = "@" + r.SenderHandle
		if r.SenderAgentName != "" {
			d.From.Agent = agents.Handle(r.SenderHandle, r.SenderAgentName, r.SenderAgentSerial)
		}
	}
	if r.SenderAgent != uuid.Nil {
		id := r.SenderAgent
		d.From.AgentID = &id
	}
	return d
}
