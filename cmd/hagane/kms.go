package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/store/db"
)

// kmsCmd is hagane kms status: every enterprise with a key of its own and
// whether Hagane can use it (docs/design/customer-kms.md §4).
func kmsCmd(ctx context.Context, args []string) error {
	if len(args) != 1 || args[0] != "status" {
		return errors.New("usage: hagane kms status")
	}
	dsn, err := env("HAGANE_MIGRATE_DATABASE_URL")
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	rows, err := db.New(pool).TenantKeys(ctx)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		fmt.Println("No enterprise has a key of its own.")
		return nil
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ENTERPRISE\tPROVIDER\tKEY\tSTATE\tSINCE\tCHECKED\tERROR")
	when := func(t time.Time) string {
		if t.IsZero() || t.Unix() == 0 {
			return "-"
		}
		return t.UTC().Format(time.RFC3339)
	}
	for _, r := range rows {
		state := r.State
		if r.StateReason != "" {
			state += " (" + r.StateReason + ")"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.Slug, r.Provider, r.Key, state, when(r.StateChangedAt), when(r.LastCheckedAt), r.LastError)
	}
	return w.Flush()
}
