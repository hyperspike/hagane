package sql

import (
	"slices"
	"testing"
)

func TestLooksLikeSQL(t *testing.T) {
	for text, want := range map[string]bool{
		"SELECT id, name FROM users WHERE id = $1":                     true,
		"select * from code_nodes n join code_edges e on e.src = n.id": true,
		"INSERT INTO audit_events (action) VALUES ($1)":                true,
		"UPDATE jobs SET status = 'done' WHERE id = $1":                true,
		"WITH x AS (SELECT 1) DELETE FROM jobs USING x":                true,
		"delete the file from disk":                                    false,
		"select your account from the list":                            false,
		"Update failed: %w":                                            false,
		"SELECT":                                                       false,
		"selected items":                                               false,
		"SET LOCAL statement_timeout = '5s'":                           false,
		"-- name: GetUser :one\nSELECT id FROM users WHERE id = $1":    false,
	} {
		if got := LooksLikeSQL(text); got != want {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
}

func TestTableRefs(t *testing.T) {
	q := `WITH recent AS (SELECT id FROM app.events WHERE at > now() - interval '1 day')
SELECT u.name FROM users u
JOIN recent r ON r.id = u.id
WHERE u.id IN (SELECT user_id FROM memberships)`
	refs := TableRefs("svc.go::Recent", q, 10)
	var got []string
	for _, r := range refs {
		if r.Src != "svc.go::Recent" || r.Kind != "references" || r.NodeKind != "table|view" {
			t.Fatalf("ref %+v", r)
		}
		if r.Qualified != "" {
			got = append(got, "q:"+r.Qualified)
		} else {
			got = append(got, r.Name)
		}
	}
	slices.Sort(got)
	// recent is a CTE, u and r are aliases.
	if !slices.Equal(got, []string{"memberships", "q:app.events", "users"}) {
		t.Fatalf("refs %v", got)
	}
	for _, r := range refs {
		if r.Name == "users" && r.Line != 11 {
			t.Errorf("users on line %d, want 11", r.Line)
		}
	}
	if refs := TableRefs("x", "delete the file from disk", 1); refs != nil {
		t.Errorf("prose gave refs: %+v", refs)
	}
}
