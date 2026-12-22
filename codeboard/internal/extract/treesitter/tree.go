package treesitter

import "strings"

// Tree is a parsed file: every node, named and anonymous, in preorder.
type Tree struct {
	src   []byte
	lang  *Language
	nodes []node
}

type node struct {
	sym, field       uint16
	parent           int32
	firstChild, next int32
	start, end       uint32
	startRow, endRow uint32
	flags            uint8
}

const (
	flagNamed   = 1
	flagMissing = 2
	flagExtra   = 4
)

// Source is the parsed text.
func (t *Tree) Source() []byte { return t.src }

// Root is the tree's root node.
func (t *Tree) Root() Node { return Node{t, 0} }

// Len is the number of nodes.
func (t *Tree) Len() int { return len(t.nodes) }

// Node is a handle on one node of a Tree. The zero Node is null: every
// method on it returns a zero value, so lookups can chain.
type Node struct {
	t *Tree
	i int32
}

func (n Node) get() *node {
	if n.t == nil {
		return nil
	}
	return &n.t.nodes[n.i]
}

// IsNull reports whether n is the null node.
func (n Node) IsNull() bool { return n.t == nil }

// Kind is the node's type, such as "function_definition" for a named node
// or the token text, such as "def", for an anonymous one.
func (n Node) Kind() string {
	nd := n.get()
	if nd == nil {
		return ""
	}
	if nd.sym == 0xffff {
		return "ERROR"
	}
	if int(nd.sym) < len(n.t.lang.symbols) {
		return n.t.lang.symbols[nd.sym]
	}
	return ""
}

// Field is the name of the field this node fills in its parent, or "".
func (n Node) Field() string {
	nd := n.get()
	if nd == nil || nd.field == 0 || int(nd.field) >= len(n.t.lang.fields) {
		return ""
	}
	return n.t.lang.fields[nd.field]
}

// Named reports whether the node is named (not a bare token).
func (n Node) Named() bool { nd := n.get(); return nd != nil && nd.flags&flagNamed != 0 }

// Missing reports a node the parser inserted to recover from an error.
func (n Node) Missing() bool { nd := n.get(); return nd != nil && nd.flags&flagMissing != 0 }

// Extra reports a node that may appear anywhere, such as a comment.
func (n Node) Extra() bool { nd := n.get(); return nd != nil && nd.flags&flagExtra != 0 }

// IsError reports an ERROR node.
func (n Node) IsError() bool { nd := n.get(); return nd != nil && nd.sym == 0xffff }

// StartByte and EndByte are the node's byte range in Source.
func (n Node) StartByte() int {
	nd := n.get()
	if nd == nil {
		return 0
	}
	return int(nd.start)
}

// EndByte is the end of the node's byte range (exclusive).
func (n Node) EndByte() int {
	nd := n.get()
	if nd == nil {
		return 0
	}
	return int(nd.end)
}

// StartLine is the node's first line, counting from 1.
func (n Node) StartLine() int {
	nd := n.get()
	if nd == nil {
		return 0
	}
	return int(nd.startRow) + 1
}

// EndLine is the node's last line, counting from 1.
func (n Node) EndLine() int {
	nd := n.get()
	if nd == nil {
		return 0
	}
	return int(nd.endRow) + 1
}

// Text is the node's source text.
func (n Node) Text() string {
	nd := n.get()
	if nd == nil {
		return ""
	}
	return string(n.t.src[nd.start:nd.end])
}

// Parent is the enclosing node, or null for the root.
func (n Node) Parent() Node {
	nd := n.get()
	if nd == nil || nd.parent < 0 {
		return Node{}
	}
	return Node{n.t, nd.parent}
}

// FirstChild is the first child, named or not.
func (n Node) FirstChild() Node {
	nd := n.get()
	if nd == nil || nd.firstChild < 0 {
		return Node{}
	}
	return Node{n.t, nd.firstChild}
}

// NextSibling is the following child of the same parent.
func (n Node) NextSibling() Node {
	nd := n.get()
	if nd == nil || nd.next < 0 {
		return Node{}
	}
	return Node{n.t, nd.next}
}

// Children are all children in order.
func (n Node) Children() []Node {
	var out []Node
	for c := n.FirstChild(); !c.IsNull(); c = c.NextSibling() {
		out = append(out, c)
	}
	return out
}

// NamedChildren are the named children in order.
func (n Node) NamedChildren() []Node {
	var out []Node
	for c := n.FirstChild(); !c.IsNull(); c = c.NextSibling() {
		if c.Named() {
			out = append(out, c)
		}
	}
	return out
}

// ChildByField is the first child filling field, or null.
func (n Node) ChildByField(field string) Node {
	for c := n.FirstChild(); !c.IsNull(); c = c.NextSibling() {
		if c.Field() == field {
			return c
		}
	}
	return Node{}
}

// ChildrenByField are all children filling field.
func (n Node) ChildrenByField(field string) []Node {
	var out []Node
	for c := n.FirstChild(); !c.IsNull(); c = c.NextSibling() {
		if c.Field() == field {
			out = append(out, c)
		}
	}
	return out
}

// ChildOfKind is the first child of the given kind, or null.
func (n Node) ChildOfKind(kind string) Node {
	for c := n.FirstChild(); !c.IsNull(); c = c.NextSibling() {
		if c.Kind() == kind {
			return c
		}
	}
	return Node{}
}

// HasChild reports whether some child (typically an anonymous token such as
// "async" or "export") has the given kind.
func (n Node) HasChild(kind string) bool { return !n.ChildOfKind(kind).IsNull() }

// Walk calls fn for n and its descendants in preorder. Returning false from
// fn skips that node's children.
func (n Node) Walk(fn func(Node) bool) {
	if n.IsNull() {
		return
	}
	// Iterative, so deeply nested source cannot exhaust the goroutine stack.
	stack := []Node{n}
	for len(stack) > 0 {
		c := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if !fn(c) {
			continue
		}
		kids := c.Children()
		for i := len(kids) - 1; i >= 0; i-- {
			stack = append(stack, kids[i])
		}
	}
}

// Sexp renders the named structure, for tests and debugging.
func (n Node) Sexp() string {
	var b strings.Builder
	var rec func(Node)
	rec = func(x Node) {
		if f := x.Field(); f != "" {
			b.WriteString(f + ": ")
		}
		b.WriteString("(" + x.Kind())
		for _, c := range x.NamedChildren() {
			b.WriteString(" ")
			rec(c)
		}
		b.WriteString(")")
	}
	if !n.IsNull() {
		rec(n)
	}
	return b.String()
}
