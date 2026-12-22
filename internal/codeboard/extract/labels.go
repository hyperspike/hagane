package extract

import (
	"regexp"
	"strings"
)

// LabelKinds are the node kinds a one-word diagram label may name.
// Protobuf messages are left out: they nest, and nested ones carry
// generic names (a "Worker" in an endpoint target).
const LabelKinds = "class|struct|interface|record|protocol|trait|enum|table|service|component|entity"

var (
	labelWordRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{2,}$`)
	// labelStop are words diagrams use for flow, not names.
	labelStop = map[string]bool{"start": true, "end": true, "begin": true, "stop": true, "done": true, "yes": true,
		"no": true, "true": true, "false": true, "ok": true, "error": true, "fail": true, "failed": true,
		"success": true, "retry": true, "next": true, "init": true, "idle": true, "other": true, "none": true}
)

// LabelRefs are the refs a one-word diagram label makes: to the one type,
// table, service or component of that name in the corpus (a table also
// lower-cased), inferred. Short all-capital words (API, DB) and flow
// words (Start, Yes) are not names.
func LabelRefs(src, label string, line int) []Ref {
	if !labelWordRe.MatchString(label) || labelStop[strings.ToLower(label)] ||
		len(label) <= 4 && strings.ToUpper(label) == label {
		return nil
	}
	refs := []Ref{{Src: src, Kind: "references", Line: line, NodeKind: LabelKinds, Name: label, Unique: true, Sole: true}}
	if lower := strings.ToLower(label); lower != label {
		refs = append(refs, Ref{Src: src, Kind: "references", Line: line, NodeKind: "table", Name: lower, Unique: true,
			Sole: true})
	}
	return refs
}
