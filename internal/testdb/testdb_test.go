package testdb

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestLoginRolesLockIsClusterWide checks that creating the test login roles
// waits for a roles lock held from another database. Each test runs in its
// own database, and advisory locks are per database, so a lock taken in the
// test's database let parallel test packages race to create the same
// cluster-wide role.
func TestLoginRolesLockIsClusterWide(t *testing.T) {
	NewDB(t) // skips without TEST_DATABASE_URL; creates the roles first
	admin := os.Getenv("TEST_DATABASE_URL")
	ctx := context.Background()

	const hold = 500 * time.Millisecond
	locked := make(chan struct{})
	released := make(chan time.Time, 1)
	errs := make(chan error, 1)
	go func() {
		conn, err := pgx.Connect(ctx, admin)
		if err != nil {
			errs <- err
			close(locked)
			return
		}
		defer func() { _ = conn.Close(ctx) }()
		if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock(hashtext($1))", rolesLockKey); err != nil {
			errs <- err
			close(locked)
			return
		}
		close(locked)
		time.Sleep(hold)
		released <- time.Now()
		if _, err := conn.Exec(ctx, "SELECT pg_advisory_unlock(hashtext($1))", rolesLockKey); err != nil {
			errs <- err
		}
	}()
	<-locked
	select {
	case err := <-errs:
		t.Fatalf("hold roles lock: %v", err)
	default:
	}

	ensureLoginRoles(t, admin)
	returned := time.Now()

	select {
	case at := <-released:
		if returned.Before(at) {
			t.Fatalf("ensureLoginRoles returned %v before the lock was released", at.Sub(returned))
		}
	default:
		t.Fatal("ensureLoginRoles returned while another session held the roles lock")
	}
	select {
	case err := <-errs:
		t.Fatalf("release roles lock: %v", err)
	default:
	}
}
