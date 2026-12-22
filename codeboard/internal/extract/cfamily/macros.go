package cfamily

import "regexp"

// Unexpanded macros are the main cause of misparses in real C and C++:
// export and attribute macros before declarations (LUA_API int f(),
// class LEVELDB_EXPORT DB), and namespace-opening macros on their own line
// (FMT_BEGIN_NAMESPACE). maskMacros blanks those three shapes with spaces
// before parsing, which keeps every byte offset and line. Only ALL-CAPS
// names are touched, and only in positions where a type or declaration
// name must follow.
var (
	macroWord = `[A-Z_][A-Z0-9_]*[A-Z0-9](?:\([^()\n]*\))?`
	// MACRO... [specifiers] Type [*&] name(  (names may be parenthesized)
	prefixMacros = regexp.MustCompile(`(?m)^[ \t]*((?:` + macroWord + `[ \t]+)+)` +
		`(?:(?:static|inline|extern|const|virtual|explicit|constexpr|friend|unsigned|signed|struct|enum|union|class)\s+)*` +
		`[A-Za-z_]\w*(?:<[^;{}()\n]*>)?[\s*&]+\(?~?[A-Za-z_]\w*\)?\s*\(`)
	// class MACRO... Name [final] { or :
	classMacros = regexp.MustCompile(`\b(?:class|struct|union)[ \t]+((?:` + macroWord + `[ \t]+)+)[A-Za-z_]\w*[ \t]*(?:final[ \t]*)?[:{]`)
	// A line that is only a namespace or linkage macro.
	scopeMacro = regexp.MustCompile(`(?m)^[ \t]*([A-Z_][A-Z0-9_]*(?:BEGIN|END|NAMESPACE|DECLS)[A-Z0-9_]*)[ \t]*$`)
)

func maskMacros(src []byte) []byte {
	var out []byte
	blank := func(start, end int) {
		if out == nil {
			out = append([]byte(nil), src...)
		}
		for i := start; i < end; i++ {
			if out[i] != '\n' {
				out[i] = ' '
			}
		}
	}
	for _, re := range []*regexp.Regexp{prefixMacros, classMacros, scopeMacro} {
		for _, m := range re.FindAllSubmatchIndex(src, -1) {
			blank(m[2], m[3])
		}
	}
	if out == nil {
		return src
	}
	return out
}
