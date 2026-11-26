package sql

import (
	"strings"
	"testing"
)

func kinds(toks []token) string {
	var b []string
	for _, t := range toks {
		switch t.kind {
		case tIdent:
			if t.quoted {
				b = append(b, `"`+t.text+`"`)
			} else {
				b = append(b, t.text)
			}
		case tString:
			b = append(b, "'"+t.text+"'")
		case tDollar:
			b = append(b, "$"+t.text+"$")
		case tComment:
			b = append(b, "#"+strings.TrimSpace(t.text))
		default:
			b = append(b, t.text)
		}
	}
	return strings.Join(b, " ")
}

func TestLex(t *testing.T) {
	for _, c := range []struct{ src, want string }{
		{`SELECT 'it''s; here' FROM T`, `select 'it's; here' from t`},
		{`E'a\'b;c' e'\n'`, "'a'b;c' '\n'"},
		{`"Mixed ""Case"";" x`, `"Mixed "Case";" x`},
		{"`back tick` y", `"back tick" y`},
		{`$$ a; 'b $$ ; $tag$ $$ ; $tag$ $1`, `$ a; 'b $ ; $ $$ ; $ $1`},
		{`a /* x /* y; */ z; */ b -- c; d` + "\ne", `a #x /* y; */ z; b #c; d e`},
		{`x::int, a.b%ROWTYPE`, `x :: int , a . b % rowtype`},
		{`$a`, `$ a`},
		{`'unterminated; ...`, `'unterminated; ...'`},
		{`/* unterminated`, `#unterminated`},
		{`$q$ unterminated`, `$ unterminated$`},
		{"COPY t (a) FROM stdin;\n1\t'x\n\\.\nSELECT 1;", `copy t ( a ) from stdin ; select 1 ;`},
		{"\\connect db\nSELECT 1", `select 1`},
	} {
		if got := kinds(lex(c.src, 1)); got != c.want {
			t.Errorf("lex(%q) = %q, want %q", c.src, got, c.want)
		}
	}
}

func TestLexLines(t *testing.T) {
	toks := lex("a\n'b\nc'\n/* d\n*/ e $$\n$$ f", 1)
	var lines []int
	for _, t := range toks {
		lines = append(lines, t.line)
	}
	want := []int{1, 2, 4, 5, 5, 6}
	if len(lines) != len(want) {
		t.Fatalf("lines %v, want %v", lines, want)
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Fatalf("lines %v, want %v", lines, want)
		}
	}
}

func TestSplit(t *testing.T) {
	src := `-- +goose Up
-- File summary.

-- First.
CREATE TABLE a (x text DEFAULT ';'); SELECT 1; -- trailing
-- +goose StatementBegin
CREATE FUNCTION f() RETURNS int LANGUAGE sql
BEGIN ATOMIC
  SELECT CASE WHEN true THEN 1 END;
  SELECT 2;
END
-- +goose StatementEnd
-- name: Q :many
SELECT 3
-- +goose Down
DROP TABLE a;
`
	stmts, sum := split(lex(src, 1))
	if sum != "File summary." {
		t.Errorf("summary %q", sum)
	}
	var got []string
	for _, s := range stmts {
		got = append(got, kinds(s.toks[:2])+"|"+s.lead)
	}
	want := []string{"create table|First.", "select 1|", "create function|", "select 3|"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("statements %q, want %q", got, want)
	}
	if q := stmts[3].query; q == nil || q.name != "Q" || q.cmd != "many" || q.line != 13 {
		t.Errorf("query %+v", stmts[3].query)
	}
}

func TestMalformed(t *testing.T) {
	for _, src := range []string{"", ";", "CREATE", "CREATE TABLE", "CREATE TABLE t (", "CREATE INDEX ON", "ALTER TABLE",
		"CREATE FUNCTION f(", "CREATE TRIGGER t", "CREATE POLICY p ON", "COMMENT ON COLUMN x IS 'y'", "CREATE TYPE t AS ENUM (",
		"SELECT * FROM", "INSERT INTO t (", "CREATE TABLE t (a int REFERENCES", "ALTER TABLE t ADD FOREIGN KEY (a) REFERENCES",
		"CREATE SEQUENCE s OWNED BY", "DO $$", ")))(((", "CREATE VIEW v AS WITH x AS (", "SELECT a.b.c.d.e FROM x%rowtype"} {
		f := parseFile("x.sql", src)
		newCorpus([]*fileParse{f}).emit()
	}
}
