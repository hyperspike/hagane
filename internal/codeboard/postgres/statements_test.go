package postgres

import (
	"strings"
	"testing"
)

// TestStatementsCoversSqlc: the recording DBTX reaches every kind of
// generated method (:one, :many, :exec, :execrows) and keeps the SQL as
// sqlc sends it, with its name.
func TestStatementsCoversSqlc(t *testing.T) {
	st := Statements()
	if len(st) < 200 {
		t.Fatalf("recorded %d statements; sqlc generates over 300", len(st))
	}
	for _, name := range []string{"FindCodeNodes", "GetCodeNodeByKey", "GetCodeBlob", "FileBlobOf", "InsertCodeEdges", "AdvanceCodeGraph"} {
		sql, ok := st[name]
		if !ok {
			t.Errorf("%s not recorded", name)
			continue
		}
		if !strings.HasPrefix(sql, "-- name: "+name+" ") || strings.Contains(sql, "sqlc.") || strings.Contains(sql, "@") {
			t.Errorf("%s recorded as %.120q, not as sent", name, sql)
		}
	}
}
