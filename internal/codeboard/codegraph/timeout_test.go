package codegraph

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestIsTimeout(t *testing.T) {
	expired, cancel := context.WithTimeout(context.Background(), 0)
	defer cancel()
	<-expired.Done()
	bg := context.Background()
	for _, c := range []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{"none", bg, nil, false},
		{"statement_timeout", bg, fmt.Errorf("traverse: %w", &pgconn.PgError{Code: "57014"}), true},
		{"graph busy", bg, &pgconn.PgError{Code: "55P03"}, false},
		{"context deadline", bg, context.DeadlineExceeded, true},
		{"error after the deadline", expired, errors.New("conn closed"), true},
		{"resource limit", bg, &pgconn.PgError{Code: "54000"}, false},
		{"other", bg, errors.New("boom"), false},
		{"caller cancelled", bg, context.Canceled, false},
	} {
		if got := isTimeout(c.ctx, c.err); got != c.want {
			t.Errorf("%s: isTimeout = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestIsBusy(t *testing.T) {
	if !isBusy(fmt.Errorf("traverse: %w", &pgconn.PgError{Code: "55P03"})) {
		t.Error("55P03 is not busy")
	}
	if isBusy(&pgconn.PgError{Code: "57014"}) || isBusy(nil) {
		t.Error("busy for a timeout or no error")
	}
}

func TestQueryTimeoutDefault(t *testing.T) {
	if got := (&Service{}).queryTimeout(); got != DefaultQueryTimeout {
		t.Errorf("zero QueryTimeout = %v, want %v", got, DefaultQueryTimeout)
	}
	if got := (&Service{QueryTimeout: -1}).queryTimeout(); got >= 0 {
		t.Errorf("negative QueryTimeout = %v, want no limit", got)
	}
}
