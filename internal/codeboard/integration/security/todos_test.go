package security

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/todos"
)

// TestTodoIsolation: a scope's todos are visible to its readers only, and
// a claim is held against other writers but not the scope's maintainers.
func TestTodoIsolation(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	svc := todos.New(w.db.App, nil)
	const scope = "acme/platform/payments"
	td, _, err := svc.Create(ctx, w.paymentsWriter, todos.CreateInput{Scope: scope, Title: "rotate the webhook secret"})
	if err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]memory.Principal{"billing writer": w.billingWriter, "globex owner": w.globexOwner,
		"no grants": w.nobody, "reader of the parent only": w.teamReader} {
		if _, err := svc.Get(ctx, p, td.ID); !errors.Is(err, memory.ErrNotFound) {
			t.Errorf("%s reads the todo: %v", name, err)
		}
		if list, err := svc.List(ctx, p, todos.ListInput{Scope: scope}); err == nil && len(list) > 0 {
			t.Errorf("%s lists %d todos", name, len(list))
		}
		if _, err := svc.Claim(ctx, p, td.ID, 1); err == nil {
			t.Errorf("%s claims the todo", name)
		}
	}
	if list, err := svc.List(ctx, w.paymentsReader, todos.ListInput{Scope: scope}); err != nil || len(list) != 1 {
		t.Fatalf("reader lists: %d, %v", len(list), err)
	}
	if _, err := svc.Claim(ctx, w.paymentsReader, td.ID, 1); !errors.Is(err, memory.ErrForbidden) {
		t.Errorf("reader claims: %v", err)
	}

	if _, err := svc.Claim(ctx, w.paymentsWriter, td.ID, 1); err != nil {
		t.Fatal(err)
	}
	var cl *todos.ClaimedError
	if _, err := svc.Claim(ctx, w.agent, td.ID, 2); err != nil {
		// The service principal is a maintainer on payments: it may take
		// over or release a claim.
		t.Errorf("maintainer takes over: %v", err)
	}
	if _, err := svc.Update(ctx, w.paymentsWriter, td.ID, 3, todos.UpdateInput{Status: todos.StatusOpen}); !errors.As(err, &cl) {
		t.Errorf("the former claimant releases the maintainer's claim: %v", err)
	}
	if rel, err := svc.Update(ctx, w.paymentsMaint, td.ID, 3, todos.UpdateInput{Status: todos.StatusOpen}); err != nil || rel.ClaimedBy != nil {
		t.Errorf("another maintainer releases: %+v, %v", rel, err)
	}
}

// TestTodoForgeryUnderRawSQL: the policies and todos_guard hold without
// the service: no one creates a todo as someone else, claims or completes
// one for someone else, changes its identity or source, skips revisions,
// changes another's claim, or deletes one.
func TestTodoForgeryUnderRawSQL(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	const scope = "acme/platform/payments"
	svc := todos.New(w.db.App, nil)
	writer := w.register(w.paymentsWriter, "laptop", scope)
	maint := w.register(w.paymentsMaint, "maint", scope)
	open, _, err := svc.Create(ctx, w.paymentsWriter, todos.CreateInput{Scope: scope, Title: "open"})
	if err != nil {
		t.Fatal(err)
	}
	held, _, err := svc.Create(ctx, w.paymentsMaint, todos.CreateInput{Scope: scope, Title: "held"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Claim(ctx, w.as(w.paymentsMaint, maint), held.ID, 1); err != nil {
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
			if err == nil && tag.RowsAffected() == 0 {
				return errors.New("no rows")
			}
			return err
		})
		if err == nil {
			t.Errorf("%s: succeeded", name)
		}
	}
	attempt := func(name string, sql string, args ...any) {
		t.Helper()
		attemptAs(w.paymentsWriter, name, uuid.Nil, sql, args...)
	}
	insert := "INSERT INTO todos (org_id, scope_id, title, created_by, created_agent, status) VALUES ($1, $2, 'forged', $3, $4, $5)"
	attemptAs(w.paymentsReader, "a reader creating", uuid.Nil, insert, sc.OrgID, sc.ID, w.paymentsReader.ID, nil, "open")
	attempt("creating as someone else", insert, sc.OrgID, sc.ID, w.paymentsMaint.ID, nil, "open")
	attemptAs(w.paymentsWriter, "creating as someone else's agent", writer.id, insert, sc.OrgID, sc.ID, w.paymentsWriter.ID, maint.id, "open")
	attempt("creating as an agent without acting as it", insert, sc.OrgID, sc.ID, w.paymentsWriter.ID, writer.id, "open")
	attempt("creating it done", "INSERT INTO todos (org_id, scope_id, title, created_by, status, completed_by, completed_at) "+
		"VALUES ($1, $2, 'x', $3, 'done', $3, now())", sc.OrgID, sc.ID, w.paymentsWriter.ID)
	attempt("creating in a scope read only as inherited", insert, sc.OrgID, w.scopes["acme/platform"].ID, w.paymentsWriter.ID, nil, "open")

	attempt("claiming for someone else",
		"UPDATE todos SET status = 'claimed', claimed_by = $2, claimed_at = now(), revision = revision + 1 WHERE id = $1",
		open.ID, w.paymentsMaint.ID)
	attemptAs(w.paymentsWriter, "claiming as someone else's agent", writer.id,
		"UPDATE todos SET status = 'claimed', claimed_by = $2, claimed_agent = $3, claimed_at = now(), revision = revision + 1 WHERE id = $1",
		open.ID, w.paymentsWriter.ID, maint.id)
	attempt("completing as someone else",
		"UPDATE todos SET status = 'done', completed_by = $2, completed_at = now(), revision = revision + 1 WHERE id = $1",
		open.ID, w.paymentsMaint.ID)
	attempt("skipping a revision", "UPDATE todos SET title = 'x', revision = revision + 2 WHERE id = $1", open.ID)
	attempt("keeping the revision", "UPDATE todos SET title = 'x' WHERE id = $1", open.ID)
	attempt("moving it to another scope", "UPDATE todos SET scope_id = $2, revision = revision + 1 WHERE id = $1",
		open.ID, w.scopes["acme/platform/billing"].ID)
	attempt("changing its creator", "UPDATE todos SET created_by = $2, revision = revision + 1 WHERE id = $1", open.ID, w.paymentsMaint.ID)
	attempt("giving it a source", "UPDATE todos SET source_kind = 'rule', source_key = 'k', repo = 'r', found_commit = 'abcdef0', "+
		"revision = revision + 1 WHERE id = $1", open.ID)
	attempt("changing someone else's claim", "UPDATE todos SET title = 'mine', revision = revision + 1 WHERE id = $1", held.ID)
	attempt("releasing someone else's claim", "UPDATE todos SET status = 'open', claimed_by = NULL, claimed_agent = NULL, "+
		"claimed_at = NULL, revision = revision + 1 WHERE id = $1", held.ID)
	attemptAs(w.paymentsReader, "a reader editing", uuid.Nil, "UPDATE todos SET title = 'x', revision = revision + 1 WHERE id = $1", open.ID)
	attempt("deleting", "DELETE FROM todos WHERE id = $1", open.ID)

	// The same statements succeed when they are legitimate, so the
	// refusals above are the policies' and the guard's, not typos.
	must := func(p memory.Principal, name string, agent uuid.UUID, sql string, args ...any) {
		t.Helper()
		err := w.asApp(p, func(tx pgx.Tx) error {
			if agent != uuid.Nil {
				if _, err := tx.Exec(ctx, "SELECT set_config('app.agent_id', $1, true)", agent.String()); err != nil {
					return err
				}
			}
			tag, err := tx.Exec(ctx, sql, args...)
			if err == nil && tag.RowsAffected() == 0 {
				return errors.New("no rows")
			}
			return err
		})
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	must(w.paymentsWriter, "creating as yourself", writer.id, insert, sc.OrgID, sc.ID, w.paymentsWriter.ID, writer.id, "open")
	must(w.paymentsWriter, "claiming as yourself", writer.id,
		"UPDATE todos SET status = 'claimed', claimed_by = $2, claimed_agent = $3, claimed_at = now(), revision = revision + 1 WHERE id = $1",
		open.ID, w.paymentsWriter.ID, writer.id)
	must(w.paymentsMaint, "the claimant releasing a claim", uuid.Nil, "UPDATE todos SET status = 'open', claimed_by = NULL, "+
		"claimed_agent = NULL, claimed_at = NULL, revision = revision + 1 WHERE id = $1", held.ID)

	// The service did not leave anything behind that a reader of another
	// scope could see.
	err = w.asApp(w.billingWriter, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM todos").Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			return errors.New(strings.Repeat("x", n))
		}
		return nil
	})
	if err != nil {
		t.Errorf("billing writer sees payments todos: %v", err)
	}
}
