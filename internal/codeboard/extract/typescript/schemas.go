package typescript

import (
	"regexp"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Links from TypeScript to the OpenAPI schemas its types come from.
//
//   - openapi-typescript generates one components interface; code names a
//     schema's type as components["schemas"]["Pet"]. That references the
//     schema node named Pet, extracted.
//   - Model generators write one exported type per schema, named after it,
//     in files whose header names the generator (orval, openapi-generator,
//     swagger-typescript-api, openapi-typescript-codegen, @hey-api). Each
//     exported interface, type alias, class or enum of such a file
//     references the schema of its name, inferred: generators may rename.

var (
	componentSchema = regexp.MustCompile(`components\s*\[\s*["']schemas["']\s*\]\s*\[\s*["']([^"']+)["']\s*\]`)
	modelGenerator  = regexp.MustCompile(`(?i)\b(?:orval|openapi-generator|openapi generator|swagger-typescript-api|openapi-typescript-codegen|@hey-api|openapi-ts)\b`)
	modelKinds      = map[string]bool{"interface": true, "type_alias": true, "class": true, "enum": true}
)

func (f *file) schemas() {
	src := string(f.tree.Source())
	for _, m := range componentSchema.FindAllStringSubmatchIndex(src, -1) {
		line := 1 + strings.Count(src[:m[0]], "\n")
		f.refs = append(f.refs, extract.Ref{Src: f.innermost(line), Kind: "references", Line: line,
			NodeKind: "schema", Name: src[m[2]:m[3]]})
	}
	if len(f.mod.Comments) == 0 || f.mod.Comments[0].Line > 5 || !modelGenerator.MatchString(f.mod.Comments[0].Text) {
		return
	}
	for _, d := range f.mod.Defs {
		if d.Parent == nil && modelKinds[d.Kind] {
			f.refs = append(f.refs, extract.Ref{Src: d.Key, Kind: "references", Line: d.StartLine,
				NodeKind: "schema", Name: d.Name, Inferred: true})
		}
	}
}
