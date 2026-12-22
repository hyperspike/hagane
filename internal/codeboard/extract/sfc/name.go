package sfc

import (
	"path"
	"strings"
)

// ComponentName is the name a component file (.vue, .svelte, .astro)
// registers under by convention: its base name, with kebab-case turned
// into PascalCase. SvelteKit's +page.svelte is Page, and Astro's
// [slug].astro is Slug: outside Vue a name is cut at "@" (+page@.svelte)
// and keeps only letters, digits, '-' and '_'. The TypeScript and web
// extractors both key a component's node as path + "::" + ComponentName.
func ComponentName(rel string) string {
	base := strings.TrimSuffix(path.Base(rel), path.Ext(rel))
	if path.Ext(rel) == ".vue" {
		return Pascal(base)
	}
	if i := strings.IndexByte(base, '@'); i >= 0 {
		base = base[:i]
	}
	base = strings.Map(func(r rune) rune {
		if r == '-' || r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, base)
	if base == "" {
		return "Component"
	}
	return Pascal(base)
}

// Pascal turns a kebab- or snake-case name into PascalCase.
func Pascal(s string) string {
	if !strings.ContainsAny(s, "-_") {
		if s == "" {
			return s
		}
		return strings.ToUpper(s[:1]) + s[1:]
	}
	var b strings.Builder
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == '-' || r == '_' }) {
		b.WriteString(strings.ToUpper(part[:1]) + part[1:])
	}
	return b.String()
}
