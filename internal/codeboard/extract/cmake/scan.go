package cmake

import "strings"

// command is one command invocation: name(args).
type command struct {
	name  string // lower case
	args  []arg
	line  int
	end   int
	above string // the comment block directly above
}

// arg is an argument: bracket and quoted arguments are not split on ';'
// or whitespace and never name a list.
type arg struct {
	s      string
	quoted bool
}

// scan reads the command invocations of a CMake file: identifiers followed
// by a parenthesised argument list, with quoted ("...") and bracket
// ([[...]]) arguments, nested parentheses, and line (#) and bracket
// (#[[...]]) comments. Malformed input is read as far as it goes.
func scan(src string) []command {
	var out []command
	line := 1
	i := 0
	var comment []string
	lastCommentEnd := -1
	for i < len(src) {
		c := src[i]
		switch c {
		case '\n':
			line++
			i++
			continue
		case ' ', '\t', '\r':
			i++
			continue
		case '#':
			if j, ok := bracketOpen(src, i+1); ok {
				body, k, nl := bracketBody(src, j)
				comment = append(comment, strings.TrimSpace(body))
				line += nl
				i = k
				lastCommentEnd = line
				continue
			}
			k := strings.IndexByte(src[i:], '\n')
			if k < 0 {
				k = len(src) - i
			}
			if lastCommentEnd != line-1 && lastCommentEnd != line {
				comment = nil
			}
			comment = append(comment, strings.TrimSpace(strings.TrimLeft(src[i:i+k], "#")))
			lastCommentEnd = line
			i += k
			continue
		}
		if !isIdentStart(c) {
			i++
			continue
		}
		j := i
		for j < len(src) && isIdent(src[j]) {
			j++
		}
		name := strings.ToLower(src[i:j])
		k := j
		for k < len(src) && (src[k] == ' ' || src[k] == '\t') {
			k++
		}
		if k >= len(src) || src[k] != '(' {
			i = j
			continue
		}
		cmd := command{name: name, line: line}
		if lastCommentEnd == line-1 {
			cmd.above = strings.TrimSpace(strings.Join(comment, "\n"))
		}
		comment, lastCommentEnd = nil, -1
		args, end, nl := scanArgs(src, k+1)
		cmd.args = args
		line += nl
		cmd.end = line
		out = append(out, cmd)
		i = end
	}
	return out
}

func isIdentStart(c byte) bool { return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func isIdent(c byte) bool      { return isIdentStart(c) || c >= '0' && c <= '9' }

// bracketOpen reports a bracket opening [[, [=[, ... at i, and where its
// body starts.
func bracketOpen(src string, i int) (int, bool) {
	if i >= len(src) || src[i] != '[' {
		return 0, false
	}
	j := i + 1
	for j < len(src) && src[j] == '=' {
		j++
	}
	if j < len(src) && src[j] == '[' {
		return j + 1, true
	}
	return 0, false
}

// bracketBody reads a bracket body starting at j (after the opening), the
// level read back from the opening; returns the body, the index after the
// closing bracket, and the newlines inside.
func bracketBody(src string, j int) (string, int, int) {
	// The opening is "[" + "="*n + "[" ending at j.
	n := 0
	for k := j - 2; k >= 0 && src[k] == '='; k-- {
		n++
	}
	closing := "]" + strings.Repeat("=", n) + "]"
	k := strings.Index(src[j:], closing)
	if k < 0 {
		return src[j:], len(src), strings.Count(src[j:], "\n")
	}
	body := src[j : j+k]
	return body, j + k + len(closing), strings.Count(body, "\n")
}

// scanArgs reads arguments up to the matching ')'.
func scanArgs(src string, i int) ([]arg, int, int) {
	var out []arg
	nl := 0
	depth := 0
	for i < len(src) {
		c := src[i]
		switch c {
		case '\n':
			nl++
			i++
		case ' ', '\t', '\r':
			i++
		case '#':
			if j, ok := bracketOpen(src, i+1); ok {
				_, k, n := bracketBody(src, j)
				nl += n
				i = k
				continue
			}
			k := strings.IndexByte(src[i:], '\n')
			if k < 0 {
				return out, len(src), nl
			}
			i += k
		case '(':
			depth++
			i++
		case ')':
			if depth == 0 {
				return out, i + 1, nl
			}
			depth--
			i++
		case '"':
			var b strings.Builder
			j := i + 1
			for j < len(src) && src[j] != '"' {
				if src[j] == '\\' && j+1 < len(src) {
					if src[j+1] == '\n' {
						nl++
						j += 2
						continue
					}
					b.WriteByte(src[j+1])
					j += 2
					continue
				}
				if src[j] == '\n' {
					nl++
				}
				b.WriteByte(src[j])
				j++
			}
			out = append(out, arg{s: b.String(), quoted: true})
			i = j + 1
		case '[':
			if j, ok := bracketOpen(src, i); ok {
				body, k, n := bracketBody(src, j)
				nl += n
				out = append(out, arg{s: strings.TrimPrefix(body, "\n"), quoted: true})
				i = k
				continue
			}
			fallthrough
		default:
			j := i
			for j < len(src) {
				d := src[j]
				if d == ' ' || d == '\t' || d == '\n' || d == '\r' || d == '(' || d == ')' || d == '"' || d == '#' {
					break
				}
				if d == '\\' && j+1 < len(src) {
					j += 2
					continue
				}
				// $<...> and ${...} may hold spaces only in odd cases; keep
				// them whole when they close on the line.
				if d == '$' && j+1 < len(src) && (src[j+1] == '<' || src[j+1] == '{') {
					closer := byte('>')
					if src[j+1] == '{' {
						closer = '}'
					}
					if k := strings.IndexByte(src[j:], closer); k > 0 && !strings.Contains(src[j:j+k], "\n") {
						j += k + 1
						continue
					}
				}
				j++
			}
			if j == i {
				j++
			}
			out = append(out, arg{s: src[i:j]})
			i = j
		}
	}
	return out, i, nl
}
