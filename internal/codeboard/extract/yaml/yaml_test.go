package yaml_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/dockerfile"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/makefile"
	"github.com/hyperspike/hagane/internal/codeboard/extract/markdown"
	"github.com/hyperspike/hagane/internal/codeboard/extract/rego"
	"github.com/hyperspike/hagane/internal/codeboard/extract/yaml"
)

const (
	ex  = codegraph.ProvenanceExtracted
	inf = codegraph.ProvenanceInferred
	amb = codegraph.ProvenanceAmbiguous
)

// withMarkdown runs the Markdown and YAML extractors together, as a client
// does, so documents link into YAML nodes.
type withMarkdown struct{}

func (withMarkdown) Name() string { return "markdown+yaml" }

func (withMarkdown) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	res, err := extract.Extract(ctx, opts, markdown.Extractor{}, yaml.Extractor{})
	if err != nil {
		return nil, nil, err
	}
	return res.Files, res.Warnings, nil
}

func run(t *testing.T) extracttest.Graph {
	t.Helper()
	g := extracttest.Run(t, yaml.Extractor{}, "testdata/repo")
	if len(g.Warnings) != 0 {
		t.Fatalf("warnings: %v", g.Warnings)
	}
	return g
}

func language(g extracttest.Graph, p string) string {
	for _, f := range g.Files {
		if f.Path == p {
			return f.Language
		}
	}
	return "<none>"
}

func TestOpenAPI(t *testing.T) {
	g := run(t)
	const api = "api/openapi.yaml::"
	g.WantNodes(t, map[string]string{
		api + "/paths/~1pets~1{id}/get":                      "operation",
		api + "/paths/~1pets~1{id}/delete":                   "operation",
		api + "/webhooks/newPet/post":                        "operation",
		api + "/components/schemas/Pet":                      "schema",
		api + "/components/schemas/Pet/properties/id":        "field",
		api + "/components/parameters/PetId":                 "parameter",
		api + "/components/responses/NotFound":               "response",
		api + "/components/requestBodies/PetBody":            "request_body",
		api + "/components/securitySchemes/bearer":           "security_scheme",
		"api/swagger.json::/definitions/Item":                "schema",
		"api/swagger.json::/paths/~1items/get":               "operation",
		"api/swagger.json::/definitions/Item/properties/sku": "field",
	})
	g.WantEdges(t, map[string]string{
		"api/openapi.yaml -contains-> " + api + "/components/schemas/Pet":                                           ex,
		api + "/components/schemas/Pet -contains-> " + api + "/components/schemas/Pet/properties/id":                ex,
		api + "/paths/~1pets~1{id}/get -references-> " + api + "/components/schemas/Pet":                            ex,
		api + "/paths/~1pets~1{id}/get -references-> " + api + "/components/responses/NotFound":                     ex,
		api + "/paths/~1pets~1{id}/delete -references-> " + api + "/components/parameters/PetId":                    ex, // path-level
		api + "/components/schemas/Pets -references-> " + api + "/components/schemas/Pet":                           ex,
		api + "/webhooks/newPet/post -references-> " + api + "/components/requestBodies/PetBody":                    ex,
		api + "/components/requestBodies/PetBody -references-> " + api + "/components/schemas/Pet/properties/owner": ex,
		// Relative files: the target is a plain YAML file, so its file node.
		api + "/components/schemas/Pet/properties/owner -references-> api/schemas/owner.yaml":    ex,
		"api/openapi.yaml -references-> api/schemas/owners.yaml":                                 ex,
		"api/swagger.json::/paths/~1items/get -references-> api/swagger.json::/definitions/Item": ex,
	})
	get := g.Nodes[api+"/paths/~1pets~1{id}/get"]
	if get.Name != "getPet" || get.QualifiedName != "GET /pets/{id}" || get.Signature != "GET /pets/{id}(id) -> 200, 404" ||
		get.Summary != "Get a pet" || get.StartLine != 10 || get.EndLine != 22 {
		t.Errorf("get operation: %+v", get)
	}
	if tags, _ := get.Attrs["tags"].([]string); len(tags) != 1 || tags[0] != "pets" {
		t.Errorf("tags %v", get.Attrs)
	}
	del := g.Nodes[api+"/paths/~1pets~1{id}/delete"]
	if del.Name != "DELETE /pets/{id}" || del.Summary != "Deletes a pet." || del.Signature != "DELETE /pets/{id}(id, force) -> 204" {
		t.Errorf("delete operation: %+v", del)
	}
	if s := g.Nodes[api+"/components/schemas/Pet"]; s.Signature != "object {id, owner, tag}" || s.Summary != "A pet for sale." {
		t.Errorf("Pet schema: %+v", s)
	}
	if s := g.Nodes["api/openapi.yaml"].Summary; s != "Pet Store: Sells pets." {
		t.Errorf("file summary %q", s)
	}
	for p, want := range map[string]string{"api/openapi.yaml": "openapi", "api/swagger.json": "openapi",
		"data/tiny.json": "openapi", "api/schemas/owner.yaml": "yaml", "data/other.json": "<none>"} {
		if got := language(g, p); got != want {
			t.Errorf("%s: language %s, want %s", p, got, want)
		}
	}
}

func TestGitHubActions(t *testing.T) {
	g := run(t)
	const ci = ".github/workflows/ci.yml"
	g.WantNodes(t, map[string]string{
		ci + "::jobs.build":                                 "job",
		ci + "::jobs.test":                                  "job",
		ci + "::jobs.build.steps.setup":                     "step",
		".github/actions/setup/action.yml::runs.steps.prep": "step",
	})
	g.WantEdges(t, map[string]string{
		ci + "::jobs.build -contains-> " + ci + "::jobs.build.steps.setup":                 ex,
		ci + "::jobs.test -references-> " + ci + "::jobs.build":                            ex,
		ci + "::jobs.call -references-> " + ci + "::jobs.test":                             ex,
		ci + "::jobs.call -imports-> .github/workflows/reuse.yml":                          ex,
		ci + "::jobs.build.steps.setup -imports-> .github/actions/setup/action.yml":        ex,
		ci + "::jobs.build -references-> scripts/check.sh":                                 ex,
		ci + "::jobs.build -references-> hack/gen.sh":                                      ex, // bash -e hack/gen.sh
		ci + "::jobs.test -references-> hack/gen.sh":                                       ex, // working-directory
		".github/actions/setup/action.yml::runs.steps.prep -references-> scripts/check.sh": ex,
	})
	if e := g.Edges[ci+"::jobs.build -references-> hack/gen.sh"]; e.Line != 16 {
		t.Errorf("script line %d, want 16", e.Line)
	}
	if n := g.Nodes[ci]; n.Summary != "CI" || n.Signature != "on push, pull_request" {
		t.Errorf("workflow file node: %+v", n)
	}
	if n := g.Nodes[ci+"::jobs.build"]; n.Summary != "Build it" || n.StartLine != 4 || n.EndLine != 18 {
		t.Errorf("build job: %+v", n)
	}
}

func TestCompose(t *testing.T) {
	g := run(t)
	g.WantNodes(t, map[string]string{
		"compose.yaml::services.web":            "service",
		"compose.yaml::services.db":             "service",
		"compose.override.yaml::services.extra": "service",
		"compose.base.yaml::services.base":      "service",
	})
	g.WantEdges(t, map[string]string{
		"compose.yaml::services.web -references-> compose.yaml::services.db":                     ex,
		"compose.yaml::services.web -references-> web/Dockerfile":                                ex,
		"compose.yaml::services.web -references-> config/web.env":                                ex,
		"compose.yaml::services.web -references-> config/app.conf":                               ex,
		"compose.yaml::services.worker -references-> compose.base.yaml::services.base":           ex,
		"compose.override.yaml::services.extra -references-> compose.yaml::services.web":         inf, // merged with -f
		"compose.override.yaml::services.extra -references-> compose.override.yaml::services.db": ex,
	})
	if s := g.Nodes["compose.yaml::services.db"].Signature; s != "image postgres:18" {
		t.Errorf("db signature %q", s)
	}
	if s := g.Nodes["compose.yaml::services.worker"].Signature; s != "" {
		t.Errorf("an interpolated image reached a signature: %q", s)
	}
	// The variable it interpolates is a read, by name.
	g.WantEdges(t, map[string]string{"compose.yaml::services.worker -references-> env:REGISTRY": ex})
}

// The older and still most common names, docker-compose.yml and its
// override, and the .yml extension, are Compose files too; a near miss of
// the name is not.
func TestComposeDockerNames(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/dockercompose", yaml.Extractor{}, dockerfile.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	g.WantNodes(t, map[string]string{
		"docker-compose.yml::services.web":            "service",
		"docker-compose.yml::services.db":             "service",
		"docker-compose.override.yml::services.extra": "service",
		"ops/compose.yml::services.cache":             "service",
	})
	g.WantEdges(t, map[string]string{
		"docker-compose.yml::services.web -references-> docker-compose.yml::services.db": ex,
		"docker-compose.yml::services.web -references-> web/Dockerfile":                  ex,
		"docker-compose.yml::services.web -configures-> env:LOG_LEVEL":                   ex,
		// docker compose merges the override over docker-compose.yml.
		"docker-compose.override.yml::services.extra -references-> docker-compose.yml::services.db": inf,
	})
	if s := g.Nodes["docker-compose.yml::services.db"].Signature; s != "image postgres:18" {
		t.Errorf("db signature %q", s)
	}
	if _, ok := g.Nodes["ops/docker-composer.yml::services.ghost"]; ok {
		t.Error("docker-composer.yml was read as a Compose file")
	}
}

func TestKubernetes(t *testing.T) {
	g := run(t)
	const app = "k8s/app.yaml::"
	g.WantNodes(t, map[string]string{
		app + "Deployment/prod/app":           "k8s_resource",
		app + "Service/prod/app":              "k8s_resource",
		"k8s/rbac.yaml::ClusterRole/view-all": "k8s_resource",
		"other3/pod.yaml::Pod/c/user":         "k8s_resource",
	})
	g.WantEdges(t, map[string]string{
		app + "Deployment/prod/app -references-> " + app + "ConfigMap/prod/app-config":                    ex,
		app + "Deployment/prod/app -references-> k8s/secret.yaml::Secret/prod/db-secret":                  ex,
		app + "Deployment/prod/app -references-> k8s/secret.yaml::PersistentVolumeClaim/prod/data":        ex,
		app + "Deployment/prod/app -references-> k8s/rbac.yaml::ServiceAccount/prod/app":                  ex,
		app + "Ingress/prod/app -references-> " + app + "Service/prod/app":                                ex,
		app + "Service/prod/app -references-> " + app + "Deployment/prod/app":                             inf, // selector
		"k8s/rbac.yaml::RoleBinding/prod/app-reader -references-> k8s/rbac.yaml::Role/prod/reader":        ex,
		"k8s/rbac.yaml::RoleBinding/prod/app-reader -references-> k8s/rbac.yaml::ServiceAccount/prod/app": ex,
		"k8s/rbac.yaml::ClusterRoleBinding/app-view -references-> k8s/rbac.yaml::ClusterRole/view-all":    ex,
		"other3/pod.yaml::Pod/c/user -references-> other1/cm.yaml::ConfigMap/a/solo":                      inf,
		"other3/pod.yaml::Pod/c/user -references-> other1/cm.yaml::ConfigMap/a/shared":                    amb,
		"other3/pod.yaml::Pod/c/user -references-> other2/cm.yaml::ConfigMap/b/shared":                    amb,
		"k8s/kustomization.yaml -imports-> k8s/app.yaml":                                                  ex,
		"k8s/kustomization.yaml -imports-> base/kustomization.yaml":                                       ex, // a directory
		"k8s/kustomization.yaml -imports-> k8s/secret.yaml":                                               ex, // patches
		"charts/app/Chart.yaml::app -imports-> charts/lib/Chart.yaml::lib":                                ex,
	})
	if n := g.Nodes[app+"Deployment/prod/app"]; n.Signature != "apps/v1 Deployment" || n.StartLine != 1 || n.EndLine != 36 {
		t.Errorf("deployment: %+v", n)
	}
	if n := g.Nodes["charts/app/Chart.yaml::app"]; n.Kind != "chart" || n.Summary != "The app chart." || n.Signature != "chart app 1.2.3" {
		t.Errorf("chart: %+v", n)
	}
}

// Templates and other unparsable YAML get a file node only, with no
// warning; values never leave the client.
func TestOnlyNamesLeave(t *testing.T) {
	g := run(t)
	for _, p := range []string{"broken.yaml", "charts/app/templates/cm.yaml", "charts/app/templates/deploy.yaml"} {
		if _, ok := g.Nodes[p]; !ok {
			t.Errorf("no file node for %s", p)
		}
		for k := range g.Nodes {
			if strings.HasPrefix(k, p+"::") {
				t.Errorf("unexpected node %s", k)
			}
		}
	}
	b, err := json.Marshal(g.Files)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"hunter2", "s3cr3t-value", "very-secret-config-value", "do-not-send", "secrets.TOKEN", "service_healthy"} {
		if strings.Contains(string(b), secret) {
			t.Errorf("value %q reached the extraction", secret)
		}
	}
}

// Compose environment, Actions env: and container env entries set
// variables: edges to env nodes, names only.
func TestEnvironmentVariables(t *testing.T) {
	g := run(t)
	g.WantEdges(t, map[string]string{
		"compose.yaml::services.web -configures-> env:PASSWORD":           ex,
		"compose.override.yaml::services.db -configures-> env:X":          ex,
		".github/workflows/ci.yml::jobs.build -configures-> env:TOKEN":    ex,
		"k8s/app.yaml::Deployment/prod/app -configures-> env:DB_PASSWORD": ex,
	})
}

func TestDocumentsLinkIntoYAML(t *testing.T) {
	g := extracttest.Run(t, withMarkdown{}, "testdata/repo")
	g.WantEdges(t, map[string]string{
		"docs/api.md::api -references-> api/openapi.yaml::/components/schemas/Pet": ex,
		"docs/api.md::api -references-> .github/workflows/ci.yml":                  ex,
	})
}

func TestLimits(t *testing.T) {
	dir := t.TempDir()
	write := func(name, s string) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	big := strings.Repeat("# padding\n", yaml.MaxSource/10+1)
	write("big.yaml", big)
	write("big.json", `{"openapi": "3.0.0", "x": "`+big+`"}`)
	write("lock.json", `{"x": "`+strings.Repeat("a", yaml.MaxSource)+`"}`)
	// Billion laughs: aliases are never expanded.
	var laughs strings.Builder
	laughs.WriteString("a: &a [x, x, x, x, x, x, x, x, x]\n")
	for i := 'b'; i <= 'z'; i++ {
		laughs.WriteString(string(i) + ": &" + string(i) + " [")
		for j := range 9 {
			if j > 0 {
				laughs.WriteString(", ")
			}
			laughs.WriteString("*" + string(i-1))
		}
		laughs.WriteString("]\n")
	}
	laughs.WriteString("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: x}\nspec: *z\n")
	write("laughs.yaml", laughs.String())
	write("deep.yaml", strings.Repeat("[", 5000)+strings.Repeat("]", 5000)+"\n")
	write("merge.yaml", "a: &a {<<: *a}\napiVersion: v1\nkind: Pod\nmetadata: {name: p}\n")

	start := time.Now()
	g := extracttest.Run(t, yaml.Extractor{}, dir)
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("hostile input took %v", d)
	}
	if len(g.Warnings) != 2 || !strings.Contains(g.Warnings[0], "big.json") || !strings.Contains(g.Warnings[1], "big.yaml") {
		t.Errorf("warnings: %v", g.Warnings)
	}
	for _, p := range []string{"big.yaml", "big.json", "lock.json"} {
		if _, ok := g.Nodes[p]; ok {
			t.Errorf("%s was extracted", p)
		}
	}
	g.WantNodes(t, map[string]string{"laughs.yaml::ConfigMap/x": "k8s_resource", "deep.yaml": "file"})
}

func TestGatekeeper(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/gatekeeper", yaml.Extractor{}, rego.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const tmpl = "template.yaml::ConstraintTemplate/k8srequiredlabels"
	const r = tmpl + "/rego/"
	g.WantNodes(t, map[string]string{
		r + "data.k8srequiredlabels": "package",
		r + "missing":                "rule",
		r + "violation":              "rule",
		tmpl + "/lib.0/ok":           "rule",
		"template.yaml::K8sRequiredLabels/must-have-owner": "k8s_resource",
	})
	if n := g.Nodes[r+"missing"]; n.StartLine != 18 || n.Summary != "Labels the object lacks." {
		t.Errorf("missing: lines %d, summary %q", n.StartLine, n.Summary)
	}
	if n := g.Nodes[r+"data.k8srequiredlabels"]; n.StartLine != 13 {
		t.Errorf("package line %d, want 13", n.StartLine)
	}
	g.WantEdges(t, map[string]string{
		tmpl + " -contains-> " + r + "violation":                                 ex,
		r + "violation -references-> " + r + "missing":                           ex,
		r + "violation -calls-> lib/helpers.rego::message":                       ex,
		"template.yaml -imports-> lib/helpers.rego::data.lib.helpers":            ex,
		"template.yaml::K8sRequiredLabels/must-have-owner -references-> " + tmpl: ex,
	})
}

func TestImages(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/images", yaml.Extractor{}, makefile.Extractor{}, dockerfile.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const dep = "deploy/k8s/app.yaml::Deployment/api"
	g.WantEdges(t, map[string]string{
		// Built by Make, run by Kubernetes, Helm and kustomize.
		dep + " -references-> api/Dockerfile":                    inf,
		"deploy/chart/values.yaml -references-> api/Dockerfile":  inf,
		"deploy/kustomization.yaml -references-> api/Dockerfile": inf,
		// Built by build-push-action with metadata-action's images.
		dep + " -references-> web/Dockerfile":                                  inf,
		".github/workflows/release.yml::jobs.web -references-> web/Dockerfile": ex,
		// Built by Compose; a local tag matches by its last segment.
		dep + " -references-> worker/Dockerfile": inf,
	})
	for k, e := range g.Edges {
		if e.Kind == "references" && e.Src == "compose.yaml::services.cache" {
			t.Errorf("redis is not built here: %s", k)
		}
	}
}

func TestKustomizeAndManifestLinks(t *testing.T) {
	g := extracttest.Run(t, yaml.Extractor{}, "testdata/kustomize")
	if len(g.Warnings) != 0 {
		t.Fatalf("warnings: %v", g.Warnings)
	}
	const (
		base  = "base/kustomization.yaml"
		prod  = "overlays/prod/kustomization.yaml"
		dep   = "base/deployment.yaml::Deployment/web"
		svc   = "base/service.yaml::Service/web"
		patch = "overlays/prod/replicas.yaml::Deployment/web"
	)
	g.WantNodes(t, map[string]string{
		base + "::ConfigMap/app-config": "k8s_resource",
		base + "::Secret/creds":         "k8s_resource",
	})
	g.WantEdges(t, map[string]string{
		// Generators: the files they read, and what references them.
		base + " -references-> base/app.ini":                      ex,
		base + " -references-> base/conf/x.ini":                   ex,
		base + " -references-> base/app.env":                      ex,
		base + " -references-> base/creds.env":                    ex,
		dep + " -references-> " + base + "::ConfigMap/app-config": inf,
		dep + " -references-> " + base + "::Secret/creds":         inf,
		// Patches and replacements reference the base objects.
		patch + " -references-> " + dep:                            ex,
		prod + " -references-> " + svc:                             ex,
		prod + " -references-> " + dep:                             ex,
		prod + " -imports-> overlays/prod/charts/redis/Chart.yaml": ex,
		// Selectors, routes and services named by other objects.
		"overlays/prod/policy.yaml::NetworkPolicy/web -references-> " + dep:                          inf,
		"overlays/prod/policy.yaml::PodDisruptionBudget/web -references-> " + dep:                    inf,
		"overlays/prod/route.yaml::HTTPRoute/web -references-> overlays/prod/route.yaml::Gateway/gw": ex,
		"overlays/prod/route.yaml::HTTPRoute/web -references-> " + svc:                               ex,
		"overlays/prod/webhook.yaml::ValidatingWebhookConfiguration/web-check -references-> " + svc:  ex,
		"overlays/prod/webhook.yaml::APIService/v1.metrics.example.com -references-> " + svc:         ex,
		// A component's inline patch targets the bases of what includes
		// it; one nothing includes, the nearest copy.
		"components/tls/kustomization.yaml -references-> " + svc:   ex,
		"components/loose/kustomization.yaml -references-> " + dep: inf,
		// GitOps.
		"gitops/apps.yaml::Application/web -imports-> " + prod:    inf,
		"gitops/apps.yaml::Kustomization/base -imports-> " + base: inf,
	})
	// The patch is not a second Deployment: selectors and references
	// resolve to the base object alone.
	g.NoEdges(t, svc+" -references-> "+patch, "overlays/prod/policy.yaml::NetworkPolicy/web -references-> "+patch,
		"overlays/prod/policy.yaml::NetworkPolicy/all -references-> "+dep)
}

// TestComposeMore: a build context at the repository root through a merge
// key, top-level objects, interpolation and service hosts.
func TestComposeMore(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/compose", yaml.Extractor{}, dockerfile.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const f = "deploy/compose.yaml::"
	g.WantNodes(t, map[string]string{
		f + "networks.backend":    "network",
		f + "networks.edge":       "network",
		f + "volumes.pgdata":      "volume",
		f + "secrets.db_password": "secret",
		f + "configs.web_conf":    "config",
	})
	if s := g.Nodes[f+"networks.edge"].Signature; s != "network edge (external)" {
		t.Errorf("external network signature %q", s)
	}
	g.WantEdges(t, map[string]string{
		// The anchor's build, context: .. (the repository root).
		f + "services.web -references-> Dockerfile.app": ex,
		f + "services.api -references-> Dockerfile.app": ex,
		// Objects.
		f + "services.web -references-> " + f + "networks.backend":    ex,
		f + "services.db -references-> " + f + "networks.backend":     ex,
		f + "services.web -references-> " + f + "volumes.uploads":     ex,
		f + "services.db -references-> " + f + "volumes.pgdata":       ex,
		f + "services.web -references-> " + f + "secrets.db_password": ex,
		f + "services.db -references-> " + f + "secrets.db_password":  ex,
		f + "services.web -references-> " + f + "configs.web_conf":    ex,
		f + "configs.web_conf -references-> deploy/web.conf":          ex,
		// Interpolation reads the host's variables.
		f + "services.web -references-> env:DB_PASSWORD":      ex,
		f + "services.web -references-> env:WEB_PORT":         ex,
		f + "services.web -references-> env:THEME":            ex,
		f + "services.cache -references-> env:REDIS_PASSWORD": ex,
		// Hosts: a URL's host, user info, host:port, and a network alias.
		f + "services.web -references-> " + f + "services.db":     inf,
		f + "services.web -references-> " + f + "services.cache":  inf,
		f + "services.web -references-> " + f + "services.api":    inf,
		f + "services.migrate -references-> " + f + "services.db": inf,
	})
	g.NoEdges(t,
		f+"services.cache -references-> env:NOT_A_VAR",     // $$ is a literal $
		f+"services.web -references-> "+f+"volumes.static", // a bind mount
		f+"services.api -references-> "+f+"services.api",
	)
	b, _ := json.Marshal(g.Files)
	for _, v := range []string{"default-theme-value", "set it", "not-a-real-secret", "shop:"} {
		if strings.Contains(string(b), v) {
			t.Errorf("value %q reached the extraction", v)
		}
	}
}
