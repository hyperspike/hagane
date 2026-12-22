package security

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/agents"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/signals"
)

// as returns p acting as the registered agent and its session, as the
// server sets them after verifying the agent credential.
func (w *world) as(p memory.Principal, r registered) memory.Principal {
	w.t.Helper()
	verified, _, err := agents.New(w.db.App).Authenticate(context.Background(), p, r.token, r.session)
	if err != nil {
		w.t.Fatalf("authenticate %s: %v", r.handle, err)
	}
	return verified
}

func inboxSubjects(t *testing.T, svc *signals.Service, p memory.Principal) []string {
	t.Helper()
	list, err := svc.Inbox(context.Background(), p, signals.InboxQuery{})
	if err != nil {
		t.Fatalf("inbox: %v", err)
	}
	var out []string
	for _, s := range list {
		out = append(out, s.Subject)
	}
	return out
}

// TestSignalInboxesArePrivate: a delivery is readable only by the agent it
// was delivered to and by its sender, even between agents of one
// principal, and only while the reader can read the scope.
func TestSignalInboxesArePrivate(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	svc := signals.New(w.db.App)
	const scope = "acme/platform/payments"
	laptop := w.register(w.paymentsWriter, "laptop", scope)
	desktop := w.register(w.paymentsWriter, "desktop", scope)
	maint := w.register(w.paymentsMaint, "maint", scope)
	reader := w.register(w.paymentsReader, "reader", scope)

	sent, err := svc.Send(ctx, w.as(w.paymentsMaint, maint), signals.SendInput{Scope: scope, To: desktop.handle,
		Subject: "for desktop only", Body: "private"})
	if err != nil || sent.Recipients != 1 {
		t.Fatalf("send: %+v, %v", sent, err)
	}
	if got := inboxSubjects(t, svc, w.as(w.paymentsWriter, desktop)); len(got) != 1 || got[0] != "for desktop only" {
		t.Fatalf("desktop inbox: %v", got)
	}
	// The same person's other agent sees nothing of it.
	if got := inboxSubjects(t, svc, w.as(w.paymentsWriter, laptop)); len(got) != 0 {
		t.Errorf("laptop sees desktop's signal: %v", got)
	}
	countAs := func(p memory.Principal, agent uuid.UUID, sql string, args ...any) int {
		var n int
		if err := w.asApp(p, func(tx pgx.Tx) error {
			if agent != uuid.Nil {
				if _, err := tx.Exec(ctx, "SELECT set_config('app.agent_id', $1, true)", agent.String()); err != nil {
					return err
				}
			}
			return tx.QueryRow(ctx, sql, args...).Scan(&n)
		}); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return n
	}
	for name, c := range map[string]struct {
		p     memory.Principal
		agent uuid.UUID
		want  int
	}{
		"recipient":                                      {w.paymentsWriter, desktop.id, 1},
		"sender":                                         {w.paymentsMaint, maint.id, 1},
		"recipient's principal, no agent":                {w.paymentsWriter, uuid.Nil, 0},
		"recipient's other agent":                        {w.paymentsWriter, laptop.id, 0},
		"sender's principal, no agent":                   {w.paymentsMaint, uuid.Nil, 0},
		"another reader of the scope":                    {w.paymentsReader, reader.id, 0},
		"another principal claiming the recipient agent": {w.billingWriter, desktop.id, 0},
	} {
		if got := countAs(c.p, c.agent, "SELECT count(*) FROM signals WHERE id = $1", sent.ID); got != c.want {
			t.Errorf("%s sees %d signals, want %d", name, got, c.want)
		}
		if got := countAs(c.p, c.agent, "SELECT count(*) FROM signal_deliveries WHERE signal_id = $1", sent.ID); got != c.want {
			t.Errorf("%s sees %d deliveries, want %d", name, got, c.want)
		}
	}
	// Another agent's ack changes nothing; the recipient's is final.
	if acked, _ := svc.Ack(ctx, w.as(w.paymentsWriter, laptop), []uuid.UUID{sent.ID}); len(acked) != 0 {
		t.Errorf("laptop acknowledged desktop's delivery: %v", acked)
	}
	if acked, err := svc.Ack(ctx, w.as(w.paymentsWriter, desktop), []uuid.UUID{sent.ID}); err != nil || len(acked) != 1 {
		t.Fatalf("recipient ack: %v %v", acked, err)
	}
	if got := inboxSubjects(t, svc, w.as(w.paymentsWriter, desktop)); len(got) != 0 {
		t.Errorf("acknowledged signal still in inbox: %v", got)
	}
	if err := w.asApp(w.paymentsWriter, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('app.agent_id', $1, true)", desktop.id.String()); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "UPDATE signal_deliveries SET acked_at = NULL WHERE signal_id = $1", sent.ID)
		return err
	}); err == nil {
		t.Error("an acknowledgement was undone")
	}
	if _, err := svc.Inbox(ctx, w.paymentsWriter, signals.InboxQuery{}); reasonOf(err) != agents.ReasonUnknown {
		t.Errorf("principal-only inbox: %v", err)
	}

	// Losing access to the scope hides its signals from the inbox.
	sent2, err := svc.Send(ctx, w.as(w.paymentsMaint, maint), signals.SendInput{Scope: scope, To: reader.handle, Subject: "s2"})
	if err != nil {
		t.Fatal(err)
	}
	if got := inboxSubjects(t, svc, w.as(w.paymentsReader, reader)); len(got) != 1 {
		t.Fatalf("reader inbox before revocation: %v", got)
	}
	if _, err := w.db.Admin.Exec(ctx, "DELETE FROM scope_members WHERE principal_id = $1", w.paymentsReader.ID); err != nil {
		t.Fatal(err)
	}
	if n := countAs(w.paymentsReader, reader.id, "SELECT count(*) FROM signals WHERE id = $1", sent2.ID); n != 0 {
		t.Errorf("revoked reader still reads the signal")
	}
	// Its agent is still present in the scope, but it no longer receives:
	// fan-out checks the recipient's own access, not the sender's view.
	if _, err := svc.Send(ctx, w.as(w.paymentsMaint, maint), signals.SendInput{Scope: scope, To: reader.handle, Subject: "s3"}); !errors.Is(err, signals.ErrNoRecipient) {
		t.Errorf("sending to an agent whose principal lost access: %v", err)
	}
	b, err := svc.Send(ctx, w.as(w.paymentsMaint, maint), signals.SendInput{Scope: scope, To: "scope", Subject: "s4"})
	if err != nil || b.Recipients != 2 {
		t.Errorf("broadcast after revocation reached %d agents (%v), want 2 (laptop, desktop)", b.Recipients, err)
	}
}

// TestSignalSendingRules: sending needs writer, recipients must be present
// in the scope and able to read it, addresses that match nothing visible
// fail identically, and a serial mismatch is never redirected.
func TestSignalSendingRules(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	svc := signals.New(w.db.App)
	const scope = "acme/platform/payments"
	writer := w.register(w.paymentsWriter, "laptop", scope)
	maint := w.register(w.paymentsMaint, "maint", scope)
	reader := w.register(w.paymentsReader, "reader", scope)
	billing := w.register(w.billingWriter, "billing", "acme/platform/billing")
	asWriter := w.as(w.paymentsWriter, writer)

	if _, err := svc.Send(ctx, w.as(w.paymentsReader, reader), signals.SendInput{Scope: scope, To: writer.handle, Subject: "x"}); !errors.Is(err, memory.ErrForbidden) {
		t.Errorf("a reader sending: %v", err)
	}
	if _, err := svc.Send(ctx, asWriter, signals.SendInput{Scope: "acme/platform/billing", To: billing.handle, Subject: "x"}); !errors.Is(err, memory.ErrNotFound) {
		t.Errorf("sending in an unreadable scope: %v", err)
	}

	// Every address that reaches nothing fails the same way.
	wrongSerial := billing.handle[:strings.LastIndex(billing.handle, "-")+1] + "00000000"
	for name, to := range map[string]string{
		"agent not present in the scope":  billing.handle,
		"person with no agent here":       "@billing-writer",
		"unknown person":                  "@no-such-person",
		"unknown agent of a known person": "@payments-maintainer/ghost",
		"wrong serial":                    maint.handle[:strings.LastIndex(maint.handle, "-")+1] + "00000000",
		"wrong serial, invisible agent":   wrongSerial,
		"unknown agent id":                "agent:" + uuid.NewString(),
		"invisible agent id":              "agent:" + billing.id.String(),
		"unknown session":                 "session:" + uuid.NewString(),
		"invisible session":               "session:" + billing.session.String(),
		"unknown own agent name":          "nonexistent",
	} {
		if _, err := svc.Send(ctx, asWriter, signals.SendInput{Scope: scope, To: to, Subject: "x"}); !errors.Is(err, signals.ErrNoRecipient) {
			t.Errorf("%s (%s): %v, want ErrNoRecipient", name, to, err)
		}
	}

	// A broadcast reaches every other agent present that can read the
	// scope, never the sender itself.
	sent, err := svc.Send(ctx, w.as(w.paymentsMaint, maint), signals.SendInput{Scope: scope, To: "scope", Subject: "all hands"})
	if err != nil || sent.Recipients != 2 {
		t.Fatalf("broadcast: %+v, %v", sent, err)
	}
	if got := inboxSubjects(t, svc, w.as(w.paymentsMaint, maint)); len(got) != 0 {
		t.Errorf("sender received its own broadcast: %v", got)
	}
	// Short handles, own names and replies.
	if _, err := svc.Send(ctx, asWriter, signals.SendInput{Scope: scope, To: "@payments-maintainer/maint", Subject: "short handle"}); err != nil {
		t.Errorf("short handle: %v", err)
	}
	other := w.register(w.paymentsWriter, "desktop", scope)
	if _, err := svc.Send(ctx, asWriter, signals.SendInput{Scope: scope, To: "desktop", Subject: "own agent"}); err != nil {
		t.Errorf("own agent by name: %v", err)
	}
	inbox, _ := svc.Inbox(ctx, w.as(w.paymentsMaint, maint), signals.InboxQuery{})
	if len(inbox) != 1 || inbox[0].From.Agent != writer.handle || inbox[0].From.Person != "@payments-writer" {
		t.Fatalf("maint inbox: %+v", inbox)
	}
	reply, err := svc.Send(ctx, w.as(w.paymentsMaint, maint), signals.SendInput{ReplyTo: inbox[0].ID, Subject: "re: short handle"})
	if err != nil || reply.Recipients != 1 || reply.Scope != scope {
		t.Fatalf("reply: %+v, %v", reply, err)
	}
	if got := inboxSubjects(t, svc, w.as(w.paymentsWriter, writer)); len(got) != 2 || got[1] != "re: short handle" {
		t.Errorf("writer inbox after reply: %v", got)
	}
	if got := inboxSubjects(t, svc, w.as(w.paymentsWriter, other)); len(got) != 1 {
		t.Errorf("desktop inbox: %v", got)
	}
	// Replying to a signal you cannot read is not found.
	if _, err := svc.Send(ctx, w.as(w.billingWriter, billing), signals.SendInput{ReplyTo: inbox[0].ID, Subject: "x"}); !errors.Is(err, memory.ErrNotFound) {
		t.Errorf("reply to an unreadable signal: %v", err)
	}

	// Sending to an ended session fails and says so.
	if err := agents.New(w.db.App).EndSession(ctx, w.as(w.paymentsReader, reader)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Send(ctx, asWriter, signals.SendInput{Scope: scope, To: "session:" + reader.session.String(), Subject: "x"}); !errors.Is(err, signals.ErrSessionEnded) {
		t.Errorf("ended session: %v", err)
	}
	// Credentials are refused like in memories.
	var se *memory.SecretError
	if _, err := svc.Send(ctx, asWriter, signals.SendInput{Scope: scope, To: "desktop", Subject: "key",
		Body: "AKIA" + "Q3EGRZ7J4K2XMPLT"}); !errors.As(err, &se) {
		t.Errorf("credential in body: %v", err)
	}
}

// TestSignalForgeryUnderRawSQL: with arbitrary SQL as the app role, a
// caller cannot forge a signal's sender, deliver by hand, fan out someone
// else's signal, or edit a sent signal.
func TestSignalForgeryUnderRawSQL(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	const scope = "acme/platform/payments"
	writer := w.register(w.paymentsWriter, "laptop", scope)
	maint := w.register(w.paymentsMaint, "maint", scope)
	sent, err := signals.New(w.db.App).Send(ctx, w.as(w.paymentsMaint, maint), signals.SendInput{Scope: scope, To: writer.handle, Subject: "real"})
	if err != nil {
		t.Fatal(err)
	}
	sc := w.scopes[scope]
	attemptAs := func(p memory.Principal, name string, agent uuid.UUID, sql string, args ...any) {
		t.Helper()
		err := w.asApp(p, func(tx pgx.Tx) error {
			if agent != uuid.Nil {
				if _, err := tx.Exec(ctx, "SELECT set_config('app.agent_id', $1, true)", agent.String()); err != nil {
					return err
				}
			}
			tag, err := tx.Exec(ctx, sql, args...)
			if err == nil && tag.RowsAffected() == 0 && !strings.HasPrefix(sql, "SELECT") {
				return errors.New("no rows")
			}
			return err
		})
		if err == nil {
			t.Errorf("%s: succeeded", name)
		}
	}
	attempt := func(name string, agent uuid.UUID, sql string, args ...any) {
		t.Helper()
		attemptAs(w.paymentsWriter, name, agent, sql, args...)
	}
	reader := w.register(w.paymentsReader, "reader", scope)
	attemptAs(w.paymentsReader, "a reader sending", reader.id,
		"INSERT INTO signals (org_id, scope_id, sender_principal, sender_agent, target_kind, subject) VALUES ($1, $2, $3, $4, 'scope', 'x')",
		sc.OrgID, sc.ID, w.paymentsReader.ID, reader.id)
	insert := "INSERT INTO signals (org_id, scope_id, sender_principal, sender_agent, target_kind, target_id, subject) VALUES ($1, $2, $3, $4, 'agent', $5, 'forged')"
	attempt("sender principal of someone else", writer.id, insert, sc.OrgID, sc.ID, w.paymentsMaint.ID, writer.id, maint.id)
	attempt("sender agent of someone else", writer.id, insert, sc.OrgID, sc.ID, w.paymentsWriter.ID, maint.id, maint.id)
	attempt("sender agent without acting as it", uuid.Nil, insert, sc.OrgID, sc.ID, w.paymentsWriter.ID, writer.id, maint.id)
	attempt("deliver by hand", writer.id,
		"INSERT INTO signal_deliveries (signal_id, agent_id, principal_id, seq, org_id, scope_id, sender_principal) VALUES ($1, $2, $3, 1, $4, $5, $3)",
		sent.ID, writer.id, w.paymentsWriter.ID, sc.OrgID, sc.ID)
	attempt("fan out someone else's signal", writer.id, "SELECT cb_signal_fan_out($1)", sent.ID)
	attempt("edit a sent signal", maint.id, "UPDATE signals SET body = 'changed' WHERE id = $1", sent.ID)
	attempt("send in a scope read only as inherited", uuid.Nil,
		"INSERT INTO signals (org_id, scope_id, sender_principal, target_kind, subject) VALUES ($1, $2, $3, 'scope', 'x')",
		sc.OrgID, w.scopes["acme/platform"].ID, w.paymentsWriter.ID)
}

// TestSignalNotifyCarriesOnlyTheID: the NOTIFY payload, which a connection
// that sees every tenant receives, is the signal id and nothing else.
func TestSignalNotifyCarriesOnlyTheID(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	const scope = "acme/platform/payments"
	writer := w.register(w.paymentsWriter, "laptop", scope)
	maint := w.register(w.paymentsMaint, "maint", scope)
	conn, err := w.db.Admin.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "LISTEN codeboard_signal"); err != nil {
		t.Fatal(err)
	}
	sent, err := signals.New(w.db.App).Send(ctx, w.as(w.paymentsMaint, maint), signals.SendInput{Scope: scope, To: writer.handle,
		Subject: "secret subject", Body: "secret body"})
	if err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	n, err := conn.Conn().WaitForNotification(wctx)
	if err != nil {
		t.Fatal(err)
	}
	if n.Payload != sent.ID.String() {
		t.Errorf("NOTIFY payload %q, want only the signal id %s", n.Payload, sent.ID)
	}
}
