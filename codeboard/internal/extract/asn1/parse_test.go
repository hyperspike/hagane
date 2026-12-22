package asn1

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func texts(toks []token) []string {
	out := make([]string, len(toks))
	for i, t := range toks {
		out[i] = t.text
	}
	return out
}

func TestLex(t *testing.T) {
	src := "id-ce-x ::= { a-b 1 } -- note -- Foo\n" +
		"/* outer /* inner */ still */ X ::= SEQUENCE { a INTEGER, ..., [[ b &Type ]] } (1..2)\n" +
		"s \"say \"\"hi\"\"\" '0101'B 'FF'H a--comment\nx-"
	toks, comments := lex([]byte(src))
	want := []string{"id-ce-x", "::=", "{", "a-b", "1", "}", "Foo",
		"X", "::=", "SEQUENCE", "{", "a", "INTEGER", ",", "...", ",", "[[", "b", "&Type", "]]", "}", "(", "1", "..", "2", ")",
		"s", `"say ""hi"""`, "'0101'B", "'FF'H", "a", "x", "-"}
	if got := texts(toks); !slices.Equal(got, want) {
		t.Errorf("tokens\n got %q\nwant %q", got, want)
	}
	var cs []string
	for _, c := range comments {
		cs = append(cs, strings.TrimSpace(c.text))
	}
	if want := []string{"note", "outer /* inner */ still", "comment"}; !slices.Equal(cs, want) {
		t.Errorf("comments %q, want %q", cs, want)
	}
	if comments[0].own || !comments[1].own || comments[2].own {
		t.Errorf("own flags: %+v", comments)
	}
	if toks[7].line != 2 || toks[26].line != 3 || toks[31].line != 4 {
		t.Errorf("lines: %d %d %d", toks[7].line, toks[26].line, toks[31].line)
	}
}

func TestLexUnterminated(t *testing.T) {
	for _, src := range []string{`"open`, "/* open /* nested */", "'0101", "-- open", "x ::= {", "&", "::", "\xff\xfe A"} {
		toks, _ := lex([]byte(src))
		for _, tk := range toks {
			if tk.text == "" {
				t.Errorf("%q: empty token", src)
			}
		}
	}
}

func modOf(t *testing.T, src string) *module {
	t.Helper()
	f := parse("m.asn", []byte(src))
	if len(f.modules) != 1 {
		t.Fatalf("%d modules", len(f.modules))
	}
	return f.modules[0]
}

func TestImports(t *testing.T) {
	m := modOf(t, `M DEFINITIONS ::= BEGIN
IMPORTS a, B{} FROM M1 c, D FROM M2 id-x E FROM M3 { 1 2 } WITH DESCENDANTS F FROM M4 Other.val G FROM M5;
H ::= INTEGER
END`)
	type imp struct {
		mod, oid string
		syms     []string
	}
	var got []imp
	for _, i := range m.imports {
		got = append(got, imp{i.module, i.oid, i.symbols})
	}
	want := []imp{{"M1", "", []string{"a", "B"}}, {"M2", "", []string{"c", "D"}}, {"M3", "1.2", []string{"E"}},
		{"M4", "", []string{"F"}}, {"M5", "", []string{"G"}}}
	if len(got) != len(want) {
		t.Fatalf("imports %+v", got)
	}
	for i := range want {
		if got[i].mod != want[i].mod || got[i].oid != want[i].oid || !slices.Equal(got[i].syms, want[i].syms) {
			t.Errorf("import %d: %+v, want %+v", i, got[i], want[i])
		}
	}
	if len(m.assigns) != 1 || m.assigns[0].name != "H" {
		t.Errorf("assignments %v", m.assigns)
	}
}

func TestOID(t *testing.T) {
	for src, want := range map[string]string{
		"{ iso standard 8571 }":           "1.0.8571",
		"{ joint-iso-itu-t(2) ds(5) 29 }": "2.5.29",
		"{ itu-t recommendation x 680 }":  "0.0.x.680",
		"{ id-pkix 01 }":                  "id-pkix.1",
		"{ }":                             "",
		"{ iso(1) member-body(2) us(840) 113549 1 { 2 } }": "",
	} {
		f := &parsedFile{}
		f.toks, _ = lex([]byte(src))
		if got := f.oid(0, len(f.toks)-1); got != want {
			t.Errorf("oid(%s) = %q, want %q", src, got, want)
		}
	}
}

// TestSplit covers boundaries between assignments that only the tokens
// around `::=` decide.
func TestSplit(t *testing.T) {
	m := modOf(t, `M { 1 2 3 } DEFINITIONS AUTOMATIC TAGS ::= BEGIN
A ::= INTEGER b C ::= 5
D ::= SEQUENCE OF E F ::= BOOLEAN
g E ::= h
I E ::= { g | h }
J{T, INTEGER:n} ::= SEQUENCE SIZE (1..n) OF T
k J{BOOLEAN, 3} ::= { TRUE }
L ::= [APPLICATION 1] IMPLICIT M.Other
VisibleString ::= [UNIVERSAL 26] IMPLICIT OCTET STRING
lower-type ::= other-type
END`)
	var got []string
	for _, a := range m.assigns {
		got = append(got, a.name+"="+strings.Join(texts(m.file.toks[a.eq+1:a.end]), " "))
	}
	want := []string{"A=INTEGER", "b=5", "D=SEQUENCE OF E", "F=BOOLEAN", "g=h", "I={ g | h }",
		"J=SEQUENCE SIZE ( 1 .. n ) OF T", "k={ TRUE }", "L=[ APPLICATION 1 ] IMPLICIT M . Other",
		"VisibleString=[ UNIVERSAL 26 ] IMPLICIT OCTET STRING", "lower-type=other-type"}
	if !slices.Equal(got, want) {
		t.Errorf("assignments\n got %q\nwant %q", got, want)
	}
	if m.oid != "1.2.3" || m.tags != "AUTOMATIC" {
		t.Errorf("header oid %q tags %q", m.oid, m.tags)
	}
	if p := m.byName["J"].params; !slices.Equal(p, []string{"T", "n"}) {
		t.Errorf("params %q", p)
	}
}

func TestMalformed(t *testing.T) {
	// A module without END runs to the next header; junk between
	// assignments is absorbed, never fatal.
	f := parse("m.asn", []byte(`A DEFINITIONS ::= BEGIN
X ::= SEQUENCE { a INTEGER
sysDescr OBJECT-TYPE SYNTAX DisplayString ::= { system 1 }
B DEFINITIONS ::= BEGIN Y ::= BOOLEAN END
trailing ::= ::= ::=`))
	var names []string
	for _, m := range f.modules {
		for _, a := range m.assigns {
			names = append(names, m.name+"."+a.name)
		}
	}
	if want := []string{"A.X", "B.Y"}; !slices.Equal(names, want) {
		t.Errorf("assignments %q, want %q", names, want)
	}
}

func FuzzParse(f *testing.F) {
	paths, _ := filepath.Glob("testdata/specs/*.asn*")
	for _, p := range paths {
		if b, err := os.ReadFile(p); err == nil {
			f.Add(b)
		}
	}
	for _, s := range []string{"", "::=", "A ::=", "a B ::=", "A DEFINITIONS ::= BEGIN", "A{ ::= }", "}}}{{{ ::= ",
		"M DEFINITIONS ::= BEGIN IMPORTS FROM ; X MACRO ::= BEGIN BEGIN END", "A ::= B.&C.&D X ::= A{{"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, src []byte) {
		pf := parse("f.asn", src)
		c := newCorpus([]*parsedFile{pf, parse("g.asn", src)})
		c.resolveImports()
		c.classify()
		out := c.emit(pf)
		keys := map[string]bool{}
		for _, n := range out.Nodes {
			if keys[n.Key] || n.Name == "" || n.EndLine < n.StartLine {
				t.Fatalf("bad node %+v", n)
			}
			keys[n.Key] = true
		}
		for _, e := range out.Edges {
			if !keys[e.Src] {
				t.Fatalf("edge source %s not in file", e.Src)
			}
		}
	})
}
