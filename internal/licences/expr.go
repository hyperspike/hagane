// Package licences decides a dependency's licence against a licence policy
// (docs/design/licence-compliance.md): SPDX expressions parsed, each id
// allowed, flagged for review or denied by the enterprise's and the org's
// policies, most restrictively, with no database.
package licences

import (
	"fmt"
	"slices"
	"strings"
)

// Node is a parsed SPDX licence expression: an id (Op ""), an id WITH an
// exception (Op "WITH": ID and Exception), or AND / OR of its Args.
type Node struct {
	Op        string // "", "WITH", "AND" or "OR"
	ID        string // the licence id, as written but with deprecated ids mapped
	Exception string // after WITH
	Args      []*Node
}

// deprecated are ids SPDX has deprecated, as packages and people still
// write them, and the ids they mean.
var deprecated = map[string]string{
	"gpl-1.0": "GPL-1.0-only", "gpl-1.0+": "GPL-1.0-or-later", "gpl-2.0": "GPL-2.0-only", "gpl-2.0+": "GPL-2.0-or-later",
	"gpl-3.0": "GPL-3.0-only", "gpl-3.0+": "GPL-3.0-or-later", "lgpl-2.0": "LGPL-2.0-only", "lgpl-2.0+": "LGPL-2.0-or-later",
	"lgpl-2.1": "LGPL-2.1-only", "lgpl-2.1+": "LGPL-2.1-or-later", "lgpl-3.0": "LGPL-3.0-only", "lgpl-3.0+": "LGPL-3.0-or-later",
	"agpl-1.0": "AGPL-1.0-only", "agpl-3.0": "AGPL-3.0-only", "agpl-3.0+": "AGPL-3.0-or-later", "gfdl-1.3": "GFDL-1.3-only",
}

// maxExpr bounds what is parsed: no licence is longer.
const maxExpr = 1000

// validID says s is shaped as an SPDX id or LicenseRef: letters, digits,
// '.', '-' and a trailing '+'.
func validID(s string) bool {
	if s == "" || len(s) > 100 {
		return false
	}
	for i, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-':
		case r == '+' && i == len(s)-1 && i > 0:
		default:
			return false
		}
	}
	return true
}

func canonicalID(s string) string {
	if id, ok := deprecated[strings.ToLower(s)]; ok {
		return id
	}
	return s
}

func tokens(expr string) []string {
	var out []string
	cur := strings.Builder{}
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for _, r := range expr {
		switch {
		case r == '(' || r == ')':
			flush()
			out = append(out, string(r))
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return out
}

// Parse reads an SPDX licence expression: ids (case kept, deprecated ones
// mapped), WITH, AND, OR (binding in that order, tightest first) and
// parentheses. Operators may be in any case.
func Parse(expr string) (*Node, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil, fmt.Errorf("an empty expression")
	}
	if len(expr) > maxExpr {
		return nil, fmt.Errorf("longer than %d characters", maxExpr)
	}
	p := parser{toks: tokens(expr)}
	n, err := p.or(0)
	if err != nil {
		return nil, err
	}
	if p.i < len(p.toks) {
		return nil, fmt.Errorf("unexpected %q", p.toks[p.i])
	}
	return n, nil
}

type parser struct {
	toks []string
	i    int
}

func (p *parser) peek() string {
	if p.i < len(p.toks) {
		return p.toks[p.i]
	}
	return ""
}

// op is the next token as an operator, or "".
func (p *parser) op() string {
	switch u := strings.ToUpper(p.peek()); u {
	case "AND", "OR", "WITH":
		return u
	}
	return ""
}

const maxDepth = 50

func (p *parser) or(depth int) (*Node, error) {
	return p.binary(depth, "OR", p.and)
}

func (p *parser) and(depth int) (*Node, error) {
	return p.binary(depth, "AND", p.with)
}

func (p *parser) binary(depth int, op string, next func(int) (*Node, error)) (*Node, error) {
	first, err := next(depth)
	if err != nil {
		return nil, err
	}
	args := []*Node{first}
	for p.op() == op {
		p.i++
		n, err := next(depth)
		if err != nil {
			return nil, err
		}
		args = append(args, n)
	}
	if len(args) == 1 {
		return first, nil
	}
	// Flatten (a OR b) OR c into one OR.
	var flat []*Node
	for _, a := range args {
		if a.Op == op {
			flat = append(flat, a.Args...)
		} else {
			flat = append(flat, a)
		}
	}
	return &Node{Op: op, Args: flat}, nil
}

func (p *parser) with(depth int) (*Node, error) {
	n, err := p.primary(depth)
	if err != nil {
		return nil, err
	}
	if p.op() != "WITH" {
		return n, nil
	}
	if n.Op != "" {
		return nil, fmt.Errorf("WITH follows a licence id, not an expression")
	}
	p.i++
	exc := p.peek()
	if exc == "" || exc == "(" || exc == ")" || p.op() != "" || !validID(exc) || strings.HasSuffix(exc, "+") {
		return nil, fmt.Errorf("WITH needs an exception id")
	}
	p.i++
	return &Node{Op: "WITH", ID: n.ID, Exception: exc}, nil
}

func (p *parser) primary(depth int) (*Node, error) {
	if depth > maxDepth {
		return nil, fmt.Errorf("nested too deep")
	}
	t := p.peek()
	switch {
	case t == "":
		return nil, fmt.Errorf("the expression ends early")
	case t == "(":
		p.i++
		n, err := p.or(depth + 1)
		if err != nil {
			return nil, err
		}
		if p.peek() != ")" {
			return nil, fmt.Errorf("a ( isn't closed")
		}
		p.i++
		return n, nil
	case t == ")":
		return nil, fmt.Errorf("unexpected )")
	case p.op() != "":
		return nil, fmt.Errorf("unexpected %s", strings.ToUpper(t))
	case !validID(t):
		return nil, fmt.Errorf("%q isn't a licence id", t)
	}
	p.i++
	return &Node{ID: canonicalID(t)}, nil
}

// String writes n back as an expression, with parentheses only where
// needed.
func (n *Node) String() string {
	switch n.Op {
	case "":
		return n.ID
	case "WITH":
		return n.ID + " WITH " + n.Exception
	}
	parts := make([]string, len(n.Args))
	for i, a := range n.Args {
		parts[i] = a.String()
		if n.Op == "AND" && a.Op == "OR" {
			parts[i] = "(" + parts[i] + ")"
		}
	}
	return strings.Join(parts, " "+n.Op+" ")
}

// Key is n's canonical form, for matching: lower case, the operands of AND
// and OR sorted, so "MIT OR Apache-2.0" and "(apache-2.0 or mit)" are the
// same.
func (n *Node) Key() string {
	switch n.Op {
	case "":
		return strings.ToLower(n.ID)
	case "WITH":
		return strings.ToLower(n.ID) + " with " + strings.ToLower(n.Exception)
	}
	parts := make([]string, len(n.Args))
	for i, a := range n.Args {
		parts[i] = a.Key()
		if a.Op == "AND" || a.Op == "OR" {
			parts[i] = "(" + parts[i] + ")"
		}
	}
	slices.Sort(parts)
	parts = slices.Compact(parts)
	if len(parts) == 1 {
		return parts[0]
	}
	return strings.Join(parts, " "+strings.ToLower(n.Op)+" ")
}

// Normalize is expr parsed and written back, or an error saying why it
// isn't an expression.
func Normalize(expr string) (string, error) {
	n, err := Parse(expr)
	if err != nil {
		return "", err
	}
	return n.String(), nil
}
