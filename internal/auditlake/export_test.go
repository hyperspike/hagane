package auditlake

import (
	"context"

	"github.com/hyperspike/hagane/internal/store/db"
)

// ExportRow is Run's export of one enterprise, from a row Run read, for
// tests that hand it one read before another replica ran.
func (x *Exporter) ExportRow(ctx context.Context, d db.AuditLakesDueRow) error {
	var r Result
	return x.export(ctx, d, &r)
}
