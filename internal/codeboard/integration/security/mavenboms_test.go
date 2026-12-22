package security

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
)

// TestMavenBOMBoundaries: what BOMs manage (migration 00041) is public
// data the reference worker alone writes; the app reads it only as an
// authenticated principal and cannot run the functions that read every
// organization's BOM imports or fill their uses' versions.
func TestMavenBOMBoundaries(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	if _, err := w.db.Reference.Exec(ctx, `INSERT INTO reference_maven_boms (bom, bom_version, artifact, version)
		VALUES ('org.junit:junit-bom', '5.10.2', 'org.junit.jupiter:junit-jupiter-api', '5.10.2')`); err != nil {
		t.Fatalf("the reference role stores a BOM: %v", err)
	}
	if got := w.count(w.globexOwner, `SELECT count(*) FROM reference_maven_boms`); got != 1 {
		t.Errorf("an authenticated principal reads %d BOM entries", got)
	}
	if got := w.count(memory.Principal{}, `SELECT count(*) FROM reference_maven_boms`); got != 0 {
		t.Errorf("an unset principal reads %d BOM entries", got)
	}
	for _, q := range []string{
		`INSERT INTO reference_maven_boms (bom, bom_version, artifact, version) VALUES ('a:b', '1', 'a:c', '6.6.6')`,
		`UPDATE reference_maven_boms SET version = '0.0.1'`,
		`DELETE FROM reference_maven_boms`,
		`SELECT * FROM cb_reference_wanted_boms()`,
		`SELECT cb_reference_bom_fill()`,
	} {
		if err := w.asApp(w.owner, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, q); return err }); err == nil {
			t.Errorf("app ran %s", q)
		}
	}
	// The reference role reads tenants' rows only through the functions.
	if _, err := w.db.Reference.Exec(ctx, `UPDATE code_external_refs SET version = '6.6.6' WHERE ecosystem = 'maven'`); err == nil {
		var n int
		_ = w.db.Admin.QueryRow(ctx, `SELECT count(*) FROM code_external_refs WHERE version = '6.6.6'`).Scan(&n)
		if n != 0 {
			t.Errorf("the reference role changed %d tenant uses directly", n)
		}
	}
	if _, err := w.db.Reference.Exec(ctx, `SELECT cb_reference_bom_fill()`); err != nil {
		t.Errorf("the reference role fills versions: %v", err)
	}
}
