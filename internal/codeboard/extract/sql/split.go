package sql

import (
	"regexp"
	"strings"
)

// stmt is one SQL statement, without its comments.
type stmt struct {
	toks []token
	// lead is the comment block directly above the statement, as a summary.
	lead string
	// query is the sqlc "-- name:" annotation naming the statement, if any.
	query *queryName
}

// queryName is a sqlc query annotation: "-- name: GetMemory :one".
type queryName struct {
	name, cmd string
	line      int
	summary   string
}

var sqlcName = regexp.MustCompile(`^\s*name:\s*([A-Za-z_][A-Za-z0-9_]*)\s+:([A-Za-z]+)`)

// annotation classifies a migration tool's comment: goose (-- +goose Up),
// sql-migrate (-- +migrate Up) and dbmate (-- migrate:up). It returns the
// lower-cased directive ("up", "down", "statementbegin", "statementend") or
// "" for an ordinary comment; ok is true for any annotation, so it is left
// out of summaries.
func annotation(text string) (directive string, ok bool) {
	t := strings.TrimSpace(text)
	lt := lower(t)
	for _, p := range []string{"+goose ", "+migrate "} {
		if strings.HasPrefix(lt, p) {
			f := strings.Fields(lt[len(p):])
			if len(f) == 0 {
				return "", true
			}
			return f[0], true
		}
	}
	if strings.HasPrefix(lt, "migrate:") {
		return strings.TrimPrefix(lt, "migrate:"), true
	}
	return "", false
}

// split cuts a file's tokens into statements at semicolons, honouring
// migration annotations: Down sections are dropped and StatementEnd ends a
// statement. A SQL-standard function body (BEGIN ATOMIC ... END) is kept in
// one statement. It also returns the file's summary: its first comment
// block, when a blank line separates it from what follows.
func split(toks []token) ([]stmt, string) {
	var (
		out      []stmt
		cur      []token
		comments []token // since the last statement ended
		all      []token // every comment kept, for the file summary
		starts   = map[int]bool{}
		down     bool
		query    *queryName
		prevEnd  = -1 // last line of the previous statement
		atomic   int  // BEGIN ATOMIC / CASE nesting in the current statement
	)
	flush := func() {
		if len(cur) == 0 {
			if query != nil {
				comments = nil
			}
			return
		}
		s := stmt{toks: cur, query: query}
		s.lead = leading(comments, cur[0].line, prevEnd)
		if query != nil && query.summary == "" {
			query.summary = s.lead
		}
		starts[cur[0].line] = true
		prevEnd = cur[len(cur)-1].endLine
		out = append(out, s)
		cur, comments, query, atomic = nil, nil, nil, 0
	}
	for _, t := range toks {
		if t.kind == tComment {
			d, ann := annotation(t.text)
			switch {
			case ann && d == "down":
				flush()
				down = true
				continue
			case ann && d == "up":
				flush()
				down = false
			case down:
				continue
			case ann && (d == "statementend" || d == "statementbegin"):
				flush()
			}
			if m := sqlcName.FindStringSubmatch(t.text); m != nil && !down {
				flush()
				query = &queryName{name: m[1], cmd: m[2], line: t.line, summary: leading(comments, t.line, prevEnd)}
				starts[t.line] = true
				all = append(all, t)
				comments = nil
				prevEnd = t.line
				continue
			}
			all = append(all, t)
			comments = append(comments, t)
			continue
		}
		if down {
			continue
		}
		if t.op(";") && atomic == 0 {
			flush()
			continue
		}
		if t.kind == tIdent && !t.quoted {
			switch {
			case t.text == "atomic" && len(cur) > 0 && cur[len(cur)-1].kw("begin"):
				atomic++
			case atomic > 0 && t.text == "case":
				atomic++
			case atomic > 0 && t.text == "end":
				atomic--
			}
		}
		cur = append(cur, t)
	}
	flush()
	return out, fileSummary(all, starts)
}

// leading is the text of the comment block ending on the line before (or
// the line of) start, skipping comments on the previous statement's last
// line.
func leading(comments []token, start, prevEnd int) string {
	expect, from := start, len(comments)
	for i := len(comments) - 1; i >= 0; i-- {
		c := comments[i]
		if c.line == prevEnd || c.endLine != expect && c.endLine != expect-1 {
			break
		}
		expect, from = c.line, i
	}
	return commentText(comments[from:])
}

// fileSummary is the text of the file's first comment block, unless the
// block sits directly on a statement or query.
func fileSummary(all []token, starts map[int]bool) string {
	if len(all) == 0 {
		return ""
	}
	end := 0
	for end+1 < len(all) && all[end+1].line == all[end].endLine+1 {
		end++
	}
	if starts[all[end].endLine+1] || starts[all[end].endLine] {
		return ""
	}
	for _, c := range all[:end+1] {
		if starts[c.line] {
			return ""
		}
	}
	return commentText(all[:end+1])
}

// commentText flattens comments into a summary, dropping annotations and
// separator lines (only dashes, equals signs and the like).
func commentText(cs []token) string {
	var parts []string
	for _, c := range cs {
		if _, ann := annotation(c.text); ann || sqlcName.MatchString(c.text) {
			continue
		}
		for _, ln := range strings.Split(c.text, "\n") {
			ln = strings.TrimSpace(ln)
			ln = strings.TrimSpace(strings.TrimLeft(ln, "*"))
			if strings.Trim(ln, "-=*#~_+/ \t") == "" {
				continue
			}
			parts = append(parts, ln)
		}
	}
	return strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
}
