package reference

import (
	"bytes"
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/mod/sumdb"

	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// DBTreeState keeps the checksum database's latest signed tree in
// reference_sumdb_state (migration 00032), so a restarted worker still
// refuses a tree that does not extend the newest it verified.
type DBTreeState struct {
	Pool *pgxpool.Pool
	// Ctx bounds each read and write; sumdb's interface carries none.
	Ctx context.Context
}

// Read implements TreeState.
func (s DBTreeState) Read(name string) ([]byte, error) {
	var out []byte
	err := postgres.WithTx(s.ctx(), s.Pool, uuid.Nil, func(tx postgres.Tx) error {
		v, err := tx.Q.ReadSumDBState(s.ctx(), name)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		out = v
		return err
	})
	return out, err
}

// Swap implements TreeState: new replaces old only if old is still the
// stored value (empty: nothing stored). sumdb's client passes back what
// ReadConfig gave it, which is empty, not nil, before the first write.
func (s DBTreeState) Swap(name string, old, new []byte) error {
	return postgres.WithTx(s.ctx(), s.Pool, uuid.Nil, func(tx postgres.Tx) error {
		var n int64
		var err error
		if len(old) == 0 {
			n, err = tx.Q.InsertSumDBState(s.ctx(), db.InsertSumDBStateParams{Name: name, Value: bytes.Clone(new)})
		} else {
			n, err = tx.Q.SwapSumDBState(s.ctx(), db.SwapSumDBStateParams{Name: name, Old: old, New: bytes.Clone(new)})
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return sumdb.ErrWriteConflict
		}
		return nil
	})
}

func (s DBTreeState) ctx() context.Context {
	if s.Ctx == nil {
		return context.Background()
	}
	return s.Ctx
}
