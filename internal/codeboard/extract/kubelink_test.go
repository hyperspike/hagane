package extract_test

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
	"github.com/hyperspike/hagane/internal/codeboard/extract/markdown"
	"github.com/hyperspike/hagane/internal/codeboard/extract/yaml"
)

func TestCRDLinks(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/kube", golang.Extractor{}, yaml.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	ex := codegraph.ProvenanceExtracted
	const crd = "config/crd/bases/shop.io_carts.yaml::"
	const v1 = crd + "/spec/versions/0/schema/openAPIV3Schema"
	g.WantNodes(t, map[string]string{
		crd + "CustomResourceDefinition/carts.shop.io": "k8s_resource",
		v1:                                       "schema",
		v1 + "/properties/spec":                  "field",
		v1 + "/properties/spec/properties/items": "field",
		v1 + "/properties/spec/properties/owner/properties/name":            "field",
		crd + "/spec/versions/1/schema/openAPIV3Schema":                     "schema",
		"legacy/crd.yaml::/spec/validation/openAPIV3Schema/properties/size": "field",
	})
	if n := g.Nodes[v1+"/properties/spec"]; n.Summary != "CartSpec is the desired state of a Cart. Validation: at most 99 items" ||
		n.Signature != "object {items, owner, quantity}" || n.QualifiedName != "shop.io/v1/Cart.spec" {
		t.Errorf("spec field = %+v", n)
	}
	if s := g.Nodes[v1+"/properties/spec/properties/items"].Signature; s != "array of string [list-type=set]" {
		t.Errorf("items signature = %q", s)
	}
	if s := g.Nodes[v1+"/properties/spec/properties/quantity"].Signature; s != "[int-or-string]" {
		t.Errorf("quantity signature = %q", s)
	}
	g.WantEdges(t, map[string]string{
		crd + "CustomResourceDefinition/carts.shop.io -contains-> " + v1:                                        ex,
		v1 + " -references-> api/v1::Cart":                                                                      ex,
		crd + "/spec/versions/1/schema/openAPIV3Schema -references-> api/v2::Cart":                              ex,
		"config/samples/cart.yaml::Cart/sample -references-> " + crd + "CustomResourceDefinition/carts.shop.io": ex,
	})
	g.NoEdges(t, v1+" -references-> api/v1::CartSpec", v1+" -references-> api/v2::Cart")
}

func TestHelmLinks(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/kube", golang.Extractor{}, yaml.Extractor{}, markdown.Extractor{})
	ex, inf := codegraph.ProvenanceExtracted, codegraph.ProvenanceInferred
	const vals = "chart/values.yaml::"
	const dep = "chart/templates/deployment.yaml"
	const help = "chart/templates/_helpers.tpl::"
	g.WantNodes(t, map[string]string{
		vals + "image":            "value",
		vals + "image.repository": "value",
		vals + "image.tag":        "value",
		vals + "resources":        "value",
		vals + "global.domain":    "value",
		help + "shop.name":        "template",
		help + "shop.labels":      "template",
		"chart/charts/common/templates/_labels.tpl::common.labels": "template",
	})
	for _, k := range []string{vals + "bad key", vals + "podAnnotations.example.com/a"} {
		if _, ok := g.Nodes[k]; ok {
			t.Errorf("unexpected node %s", k)
		}
	}
	for k, want := range map[string]string{
		vals + "image.repository": "The image repository.",
		vals + "image.tag":        "Image tag (immutable tags are recommended)",
		vals + "resources":        "Resource requests and limits.",
	} {
		if got := g.Nodes[k].Summary; got != want {
			t.Errorf("%s summary = %q, want %q", k, got, want)
		}
	}
	if n := g.Nodes[vals+"image"]; n.Signature != "map" {
		t.Errorf("image signature = %q", n.Signature)
	}
	if n := g.Nodes[help+"shop.name"]; n.Summary != "Expand the name of the chart." || n.StartLine != 4 || n.EndLine != 6 {
		t.Errorf("shop.name = %+v", n)
	}
	if k := g.Nodes[dep].Attrs["kind"]; k != "Deployment" {
		t.Errorf("deployment kind = %v", k)
	}
	g.WantEdges(t, map[string]string{
		dep + " -calls-> " + help + "shop.name":                                                ex,
		dep + " -calls-> " + help + "shop.labels":                                              ex,
		help + "shop.labels -calls-> " + help + "shop.name":                                    ex,
		help + "shop.labels -calls-> chart/charts/common/templates/_labels.tpl::common.labels": ex,
		dep + " -references-> " + vals + "image.repository":                                    ex,
		dep + " -references-> " + vals + "image.tag":                                           ex,
		dep + " -references-> " + vals + "podAnnotations":                                      ex,
		dep + " -references-> " + vals + "resources":                                           ex,
		dep + " -references-> " + vals + "extraEnv":                                            ex,
		dep + " -references-> " + vals + "global.domain":                                       ex,
		dep + " -references-> chart/files/app.ini":                                             ex,
		// A dependency from a repository, found by chart name.
		"web/templates/service.yaml -calls-> chart/charts/common/templates/_labels.tpl::common.labels": inf,
		"web/templates/service.yaml -references-> web/values.yaml::image.repository":                   ex,
		// A README's code spans name its own chart's keys and templates.
		"chart/README.md::shop -references-> " + vals + "image.repository": inf,
		"chart/README.md::shop -references-> " + help + "shop.name":        inf,
	})
	g.NoEdges(t, dep+" -references-> "+vals+"image",
		"chart/README.md::shop -references-> web/values.yaml::image.repository",
		"chart/README.md::shop -references-> web/values.yaml::metrics.image.repository")
}
