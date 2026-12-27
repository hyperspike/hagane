// Package i18n is the message catalogue (docs/design/everyday.md, D14):
// one key list, messages/<locale>.json, which the SPA imports too
// (web/src/lib/i18n.ts), and Go uses for what the server writes in
// people's language, emails first. English is the only language; en-XA is
// a pseudo-locale, accented and padded, for checking that text goes
// through the catalogue.
//
// A message is text with {name} placeholders. One with " | " in it is
// plural: two forms (one | other) or three (none | one | other), picked
// by the count argument, as vue-i18n does.
package i18n

import (
	"embed"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
	"sync"
	"unicode"
)

// Default is the language a message falls back to, and the only one yet.
const Default = "en"

// Pseudo is the pseudo-locale.
const Pseudo = "en-XA"

//go:embed messages/*.json
var files embed.FS

var (
	once     sync.Once
	catalogs map[string]map[string]string
)

func load() {
	catalogs = map[string]map[string]string{}
	entries, err := files.ReadDir("messages")
	if err != nil {
		panic(err)
	}
	for _, e := range entries {
		b, err := files.ReadFile(path.Join("messages", e.Name()))
		if err != nil {
			panic(err)
		}
		m := map[string]string{}
		if err := json.Unmarshal(b, &m); err != nil {
			panic(fmt.Sprintf("i18n: %s: %v", e.Name(), err))
		}
		catalogs[strings.TrimSuffix(e.Name(), ".json")] = m
	}
	p := map[string]string{}
	for k, v := range catalogs[Default] {
		p[k] = pseudo(v)
	}
	catalogs[Pseudo] = p
}

// Locales are the languages there are messages for, Default first; the
// pseudo-locale isn't one.
func Locales() []string {
	once.Do(load)
	out := []string{Default}
	for l := range catalogs {
		if l != Default && l != Pseudo {
			out = append(out, l)
		}
	}
	slices.Sort(out[1:])
	return out
}

// Keys are the catalogue's keys, sorted.
func Keys() []string {
	once.Do(load)
	out := make([]string, 0, len(catalogs[Default]))
	for k := range catalogs[Default] {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// Has reports whether key is in the catalogue.
func Has(key string) bool {
	once.Do(load)
	_, ok := catalogs[Default][key]
	return ok
}

// Args are a message's placeholders' values.
type Args map[string]any

// T is key's message in locale (else in Default; else the key itself),
// with args put in.
func T(locale, key string, args Args) string {
	once.Do(load)
	m, ok := catalogs[locale][key]
	if !ok {
		if m, ok = catalogs[Default][key]; !ok {
			return key
		}
	}
	return Format(m, args)
}

// Format puts args into a message, choosing a plural form by "count".
func Format(m string, args Args) string {
	if strings.Contains(m, " | ") {
		forms := strings.Split(m, " | ")
		n, _ := args["count"].(int)
		i := len(forms) - 1
		switch {
		case len(forms) == 2 && n == 1:
			i = 0
		case len(forms) >= 3 && n == 0:
			i = 0
		case len(forms) >= 3 && n == 1:
			i = 1
		}
		m = forms[i]
	}
	if !strings.Contains(m, "{") {
		return m
	}
	var b strings.Builder
	for {
		open := strings.IndexByte(m, '{')
		if open < 0 {
			b.WriteString(m)
			return b.String()
		}
		end := strings.IndexByte(m[open:], '}')
		if end < 0 {
			b.WriteString(m)
			return b.String()
		}
		b.WriteString(m[:open])
		name := m[open+1 : open+end]
		if v, ok := args[name]; ok {
			fmt.Fprint(&b, v)
		} else {
			b.WriteString(m[open : open+end+1])
		}
		m = m[open+end+1:]
	}
}

var accents = map[rune]rune{
	'a': 'á', 'b': 'ƀ', 'c': 'ç', 'd': 'ð', 'e': 'é', 'f': 'ƒ', 'g': 'ĝ', 'h': 'ĥ', 'i': 'í', 'j': 'ĵ', 'k': 'ķ', 'l': 'ĺ', 'm': 'ɱ',
	'n': 'ñ', 'o': 'ó', 'p': 'þ', 'q': 'ǫ', 'r': 'ŕ', 's': 'š', 't': 'ţ', 'u': 'ú', 'v': 'ṽ', 'w': 'ŵ', 'x': 'ẋ', 'y': 'ý', 'z': 'ž',
	'A': 'Á', 'B': 'Ɓ', 'C': 'Ç', 'D': 'Ð', 'E': 'É', 'F': 'Ƒ', 'G': 'Ĝ', 'H': 'Ĥ', 'I': 'Í', 'J': 'Ĵ', 'K': 'Ķ', 'L': 'Ĺ', 'M': 'Ṁ',
	'N': 'Ñ', 'O': 'Ó', 'P': 'Þ', 'Q': 'Ǫ', 'R': 'Ŕ', 'S': 'Š', 'T': 'Ţ', 'U': 'Ú', 'V': 'Ṽ', 'W': 'Ŵ', 'X': 'Ẋ', 'Y': 'Ý', 'Z': 'Ž',
}

// pseudo is a message accented, 40% longer and bracketed, its
// placeholders and plural bars kept. web/src/lib/i18n.ts does the same.
func pseudo(m string) string {
	forms := strings.Split(m, " | ")
	for i, f := range forms {
		var b strings.Builder
		letters, depth := 0, 0
		for _, r := range f {
			switch {
			case r == '{':
				depth++
			case r == '}':
				depth = max(depth-1, 0)
			case depth == 0 && unicode.IsLetter(r):
				letters++
				if a, ok := accents[r]; ok {
					r = a
				}
			}
			b.WriteRune(r)
		}
		forms[i] = "⟦" + b.String() + strings.Repeat("·", (letters*2+4)/5) + "⟧"
	}
	return strings.Join(forms, " | ")
}
