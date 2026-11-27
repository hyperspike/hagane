package extract_test

import (
	"testing"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract/cedar"
	"vouchersecurity.com/codeboard/internal/extract/cue"
	"vouchersecurity.com/codeboard/internal/extract/extracttest"
	"vouchersecurity.com/codeboard/internal/extract/kconfig"
	"vouchersecurity.com/codeboard/internal/extract/markdown"
	"vouchersecurity.com/codeboard/internal/extract/python"
	"vouchersecurity.com/codeboard/internal/extract/rego"
	"vouchersecurity.com/codeboard/internal/extract/typescript"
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
