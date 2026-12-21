package markup

import (
	"path"
	"strings"

	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
)

// MaxHighlight is the most text Highlight tokenizes: Chroma's lexers are
// regular expressions, so the cost grows with the input.
const MaxHighlight = 512 << 10

// Token classes, Hagane's own small set (web/tokens.json colours them).
// "" is plain text.
const (
	Keyword   = "k"
	String    = "s"
	Number    = "n"
	Comment   = "c"
	Meta      = "m" // preprocessor lines, decorators
	Function  = "f"
	Type      = "t"
	Builtin   = "b"
	Constant  = "co"
	Tag       = "tg"
	Attribute = "at"
	Variable  = "v"
	Heading   = "h"
	Inserted  = "gi"
	Deleted   = "gd"
)

// Highlight splits text into lines of [class, text] runs, by the lexer for
// the file's name, or else its language. ok is false when no lexer fits or
// the text is too large; then the client shows plain lines.
func Highlight(filename, language, text string) (lines [][][2]string, ok bool) {
	if len(text) > MaxHighlight {
		return nil, false
	}
	lx := lexers.Match(path.Base(filename))
	if lx == nil && language != "" {
		lx = lexers.Get(language)
	}
	if lx == nil {
		return nil, false
	}
	it, err := chroma.Coalesce(lx).Tokenise(nil, text)
	if err != nil {
		return nil, false
	}
	line := [][2]string{}
	add := func(class, s string) {
		if s == "" {
			return
		}
		if n := len(line); n > 0 && line[n-1][0] == class {
			line[n-1][1] += s
			return
		}
		line = append(line, [2]string{class, s})
	}
	for t := it(); t != chroma.EOF; t = it() {
		class := classOf(t.Type)
		parts := strings.Split(t.Value, "\n")
		for i, part := range parts {
			if i > 0 {
				lines = append(lines, line)
				line = [][2]string{}
			}
			add(class, part)
		}
	}
	if len(line) > 0 {
		lines = append(lines, line)
	}
	return lines, true
}

func classOf(t chroma.TokenType) string {
	switch {
	case t == chroma.KeywordType || t == chroma.NameClass:
		return Type
	case t == chroma.KeywordConstant || t == chroma.NameConstant || t == chroma.NameBuiltinPseudo:
		return Constant
	case t == chroma.NameDecorator || t == chroma.CommentPreproc || t == chroma.CommentPreprocFile ||
		t == chroma.NameNamespace:
		return Meta
	case t.InCategory(chroma.Keyword):
		return Keyword
	case t == chroma.NameFunction || t == chroma.NameFunctionMagic:
		return Function
	case t == chroma.NameBuiltin:
		return Builtin
	case t == chroma.NameTag:
		return Tag
	case t == chroma.NameAttribute:
		return Attribute
	case t.InSubCategory(chroma.NameVariable):
		return Variable
	case t.InSubCategory(chroma.LiteralString):
		return String
	case t.InSubCategory(chroma.LiteralNumber):
		return Number
	case t.InCategory(chroma.Comment):
		return Comment
	case t == chroma.GenericHeading || t == chroma.GenericSubheading:
		return Heading
	case t == chroma.GenericInserted:
		return Inserted
	case t == chroma.GenericDeleted:
		return Deleted
	}
	return ""
}

// HighlightLines highlights lines (without their newlines) as one text, and
// returns exactly one entry per line.
func HighlightLines(filename, language string, lines []string) ([][][2]string, bool) {
	hl, ok := Highlight(filename, language, strings.Join(lines, "\n")+"\n")
	if !ok {
		return nil, false
	}
	out := make([][][2]string, len(lines))
	for i := range out {
		if i < len(hl) {
			out[i] = hl[i]
		} else {
			out[i] = [][2]string{}
		}
	}
	return out, true
}

// HighlightPatch highlights a unified diff's code: the old side (context
// and deletions) and the new side (context and additions) each as one text,
// so a deletion is read as the code it was. It returns one entry per patch
// line, without the +, - or space each line starts with; @@ and "\ No
// newline" lines get no runs.
func HighlightPatch(filename, patch string) ([][][2]string, bool) {
	lines := strings.Split(strings.TrimSuffix(patch, "\n"), "\n")
	var oldText, newText []string
	type ref struct{ side, at int } // side: 0 none, 1 old, 2 new
	refs := make([]ref, len(lines))
	for i, l := range lines {
		if l == "" {
			l = " " // a context line that git wrote without its space
		}
		switch l[0] {
		case ' ':
			refs[i] = ref{2, len(newText)}
			oldText, newText = append(oldText, l[1:]), append(newText, l[1:])
		case '-':
			refs[i] = ref{1, len(oldText)}
			oldText = append(oldText, l[1:])
		case '+':
			refs[i] = ref{2, len(newText)}
			newText = append(newText, l[1:])
		}
	}
	oldHL, ok1 := HighlightLines(filename, "", oldText)
	newHL, ok2 := HighlightLines(filename, "", newText)
	if !ok1 || !ok2 {
		return nil, false
	}
	out := make([][][2]string, len(lines))
	for i, r := range refs {
		switch r.side {
		case 1:
			out[i] = oldHL[r.at]
		case 2:
			out[i] = newHL[r.at]
		default:
			out[i] = [][2]string{}
		}
	}
	return out, true
}
