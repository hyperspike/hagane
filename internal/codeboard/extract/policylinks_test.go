package extract_test

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/cedar"
	"github.com/hyperspike/hagane/internal/codeboard/extract/cue"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/kconfig"
	"github.com/hyperspike/hagane/internal/codeboard/extract/markdown"
	"github.com/hyperspike/hagane/internal/codeboard/extract/python"
	"github.com/hyperspike/hagane/internal/codeboard/extract/rego"
	"github.com/hyperspike/hagane/internal/codeboard/extract/typescript"
)

func TestPolicyLinks(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/policylinks", markdown.Extractor{}, cue.Extractor{}, kconfig.Extractor{},
		cedar.Extractor{}, rego.Extractor{}, typescript.Extractor{}, python.Extractor{})
	inf := codegraph.ProvenanceInferred
	const view = `policy/app.cedarschema::App::Action::"view"`
	g.WantEdges(t, map[string]string{
		// Code spans in the languages' own forms.
		"README.md::policy-links -references-> svc.cue::#Service":                 inf,
		"README.md::policy-links -references-> Kconfig::NET_FOO":                  inf,
		"README.md::policy-links -references-> " + view:                           inf,
		"README.md::policy-links -references-> policy/authz.rego::allow":          inf,
		"README.md::policy-links -references-> policy/app.cedarschema::App::User": inf,
		// String literals outside Go.
		"web/client.ts::canView -references-> policy/authz.rego::allow": inf,
		"web/client.ts::canView -references-> " + view:                  inf,
		"tools/check.py::check -references-> policy/authz.rego::allow":  inf,
		"tools/check.py::check -references-> " + view:                   inf,
	})
}
