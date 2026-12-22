package sql

import (
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Embedded SQL: statements written in other languages' string literals
// (docs/decisions/extraction-coverage.md, "SQL in code"). Language
// extractors pass each literal to TableRefs; the tables and views it reads
// or writes become references from the enclosing declaration, resolved by
// the linker against the corpus's SQL definitions.

// Statement starts and the clauses that must follow one, so prose that
// starts with "select" or "delete" is not taken for SQL.
var (
	dmlStart  = map[string]bool{"select": true, "insert": true, "update": true, "delete": true, "with": true, "merge": true}
	dmlClause = map[string]bool{"from": true, "into": true, "set": true, "where": true, "values": true, "join": true,
		"returning": true, "using": true}
	// Words that SQL statements do not use but sentences do: "delete the
	// file from disk", "select your account from the list".
	proseWords = map[string]bool{"the": true, "an": true, "your": true, "you": true, "please": true, "this": true,
		"these": true, "those": true, "them": true, "its": true, "cannot": true, "failed": true, "could": true,
		"should": true, "would": true, "we": true, "our": true}
)

// maxEmbedded bounds the literal scanned (a whole migration in a string is
// a file's job, not a reference's).
const maxEmbedded = 64 << 10

// statementTokens returns text's tokens without comments when text reads
// as a SQL statement (or several), else nil. sqlc's generated constants
// (`-- name: GetMemory :one`) are left to the query nodes, which already
// reference the tables and the generated method.
func statementTokens(text string, line int) []token {
	if len(text) > maxEmbedded || len(text) < 12 || strings.HasPrefix(strings.TrimSpace(text), "-- name:") {
		return nil
	}
	var toks []token
	for _, t := range lex(text, line) {
		if t.kind != tComment {
			toks = append(toks, t)
		}
	}
	if len(toks) < 3 || toks[0].kind != tIdent || toks[0].quoted || !dmlStart[toks[0].text] {
		return nil
	}
	clause := false
	for _, t := range toks[1:] {
		if t.kind != tIdent || t.quoted {
			continue
		}
		if proseWords[t.text] {
			return nil
		}
		clause = clause || dmlClause[t.text]
	}
	if !clause {
		return nil
	}
	return toks
}

// LooksLikeSQL reports whether text reads as a SQL statement: it starts
// with SELECT, INSERT, UPDATE, DELETE, WITH or MERGE, has a clause that
// such a statement needs (FROM, INTO, SET, WHERE, ...), and none of the
// words that give a sentence away.
func LooksLikeSQL(text string) bool { return statementTokens(text, 1) != nil }

// TableRefs returns references from src to the tables and views that the
// SQL in text (a string literal starting on line) names in table
// positions: FROM, JOIN, INTO, UPDATE and the like, CTE names and aliases
// excluded. A schema-qualified name must match that schema; an unqualified
// one matches a table or view of that name in any schema, inferred when
// there is one and ambiguous for two or three. A table or view defined in
// several files (re-created by a later migration) is the lexically last
// file's. Text that does not read as SQL gives none.
func TableRefs(src, text string, line int) []extract.Ref {
	toks := statementTokens(text, line)
	if toks == nil {
		return nil
	}
	p := &parser{f: &fileParse{comments: map[string]string{}}, index: map[string]int{}}
	p.scan(toks, -1, scanCtx{})
	seen := map[string]bool{}
	var out []extract.Ref
	for _, u := range p.f.uses {
		if u.target != tRel || u.q.name == "" {
			continue
		}
		id := u.q.schema + "." + u.q.name
		if seen[id] {
			continue
		}
		seen[id] = true
		r := extract.Ref{Src: src, Kind: "references", Line: u.line, NodeKind: "table|view", Latest: true}
		if u.q.schema != "" {
			r.Qualified, r.Inferred = u.q.qual(), true
		} else {
			r.Name, r.Unique = u.q.name, true
		}
		out = append(out, r)
	}
	return out
}
