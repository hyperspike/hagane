package integration

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

// Runtime processes refuse to start against a database missing migrations
// their binary embeds, and start against a current one, whichever runtime
// role they connect as.
func TestCheckSchema(t *testing.T) {
	d := testdb.NewDB(t)
	ctx := context.Background()
	runtime := map[string]*pgxpool.Pool{"app": d.App, "worker": d.Worker, "mirror": d.Mirror, "graph": d.Graph}
	for name, pool := range runtime {
		if err := postgres.CheckSchema(ctx, pool); err != nil {
			t.Errorf("%s on a migrated database: %v", name, err)
		}
	}

	// The newest migration is not applied: the schema is behind.
	if _, err := d.Admin.Exec(ctx, `DELETE FROM goose_db_version
		WHERE version_id = (SELECT max(version_id) FROM goose_db_version)`); err != nil {
		t.Fatal(err)
	}
	for name, pool := range runtime {
		if err := postgres.CheckSchema(ctx, pool); !errors.Is(err, postgres.ErrSchemaBehind) {
			t.Errorf("%s with the newest migration missing: %v, want ErrSchemaBehind", name, err)
		}
	}

	// Before migration 00027 runtime roles cannot read the version table,
	// which is also reported as behind rather than as a database fault.
	if _, err := d.Admin.Exec(ctx, `REVOKE SELECT (version_id, is_applied) ON goose_db_version
		FROM codeboard_app, codeboard_worker, codeboard_mirror, codeboard_graph`); err != nil {
		t.Fatal(err)
	}
	if err := postgres.CheckSchema(ctx, d.Graph); !errors.Is(err, postgres.ErrSchemaBehind) {
		t.Errorf("without the grant: %v, want ErrSchemaBehind", err)
	}
}
