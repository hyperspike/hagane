package terraform_test

import (
	"context"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/terraform"
)

const ex = codegraph.ProvenanceExtracted

func TestModules(t *testing.T) {
	g := extracttest.Run(t, terraform.Extractor{}, "testdata/repo")
	if len(g.Warnings) != 0 {
		t.Fatalf("warnings: %v", g.Warnings)
	}
	g.WantNodes(t, map[string]string{
		"main.tf":                        "file",
		"variables.tf":                   "file",
		"modules/vpc/main.tf":            "file",
		"modules/vpc/outputs.tf":         "file",
		".::module":                      "terraform_module",
		"modules/vpc::module":            "terraform_module",
		".::provider.aws":                "provider",
		".::provider.aws.west":           "provider",
		".::local.name":                  "local",
		".::local.tags":                  "local",
		".::aws_s3_bucket.logs":          "resource",
		".::aws_instance.web":            "resource",
		".::data.aws_ami.base":           "data",
		".::module.vpc":                  "module_call",
		".::module.consul":               "module_call",
		".::module.private":              "module_call",
		".::output.vpc_id":               "output",
		".::output.sizes":                "output",
		".::var.region":                  "variable",
		".::var.prefix":                  "variable",
		".::var.cidr":                    "variable",
		".::var.instances":               "variable",
		".::var.disks":                   "variable",
		"modules/vpc::var.cidr":          "variable",
		"modules/vpc::aws_vpc.this":      "resource",
		"modules/vpc::aws_subnet.a":      "resource",
		"modules/vpc::output.vpc_id":     "output",
		"modules/vpc::output.subnet_ids": "output",
	})
	// Plus workloads.tf, servers.tf, their four resources and three bare
	// file nodes for file references.
	if n := len(g.Nodes); n != 37 {
		t.Errorf("%d nodes, want 37", n)
	}
	g.WantEdges(t, map[string]string{
		".::module -contains-> main.tf":                                          ex,
		".::module -contains-> variables.tf":                                     ex,
		"modules/vpc::module -contains-> modules/vpc/outputs.tf":                 ex,
		"main.tf -contains-> .::aws_s3_bucket.logs":                              ex,
		"main.tf -contains-> .::local.name":                                      ex,
		"variables.tf -contains-> .::var.region":                                 ex,
		".::provider.aws -references-> .::var.region":                            ex,
		".::local.name -references-> .::var.prefix":                              ex,
		".::local.tags -references-> .::local.name":                              ex,
		".::aws_s3_bucket.logs -references-> .::provider.aws.west":               ex,
		".::aws_s3_bucket.logs -references-> .::local.name":                      ex,
		".::aws_instance.web -references-> .::var.instances":                     ex, // count
		".::aws_instance.web -references-> .::data.aws_ami.base":                 ex,
		".::aws_instance.web -references-> .::module.vpc":                        ex,
		".::aws_instance.web -references-> modules/vpc::output.subnet_ids":       ex,
		".::aws_instance.web -references-> .::var.disks":                         ex, // dynamic for_each
		".::aws_instance.web -references-> .::aws_s3_bucket.logs":                ex, // depends_on, replace_triggered_by
		".::module.vpc -imports-> modules/vpc::module":                           ex,
		".::module.vpc -references-> .::var.cidr":                                ex,
		".::module.vpc -references-> .::provider.aws.west":                       ex,
		".::output.vpc_id -references-> .::module.vpc":                           ex,
		".::output.vpc_id -references-> modules/vpc::output.vpc_id":              ex,
		".::output.sizes -references-> .::var.disks":                             ex,
		"modules/vpc::aws_vpc.this -references-> modules/vpc::var.cidr":          ex,
		"modules/vpc::aws_subnet.a -references-> modules/vpc::aws_vpc.this":      ex,
		"modules/vpc::output.vpc_id -references-> modules/vpc::aws_vpc.this":     ex,
		"modules/vpc::output.subnet_ids -references-> modules/vpc::aws_subnet.a": ex,
		// File references: file functions and local Helm charts.
		".::helm_release.app -references-> charts/app/Chart.yaml":               ex,
		".::helm_release.app -references-> templates/values.tpl":                ex,
		".::helm_release.app -references-> .::local.name":                       ex,
		".::null_resource.init -references-> scripts/init.sh":                   ex, // path.module
		".::null_resource.init -references-> .::var.prefix":                     ex,
		"modules/vpc::aws_instance.bastion -references-> scripts/init.sh":       ex, // path.root
		"modules/vpc::aws_instance.bastion -references-> charts/app/Chart.yaml": ex,
	})
	for _, k := range []string{"scripts/init.sh", "charts/app/Chart.yaml", "templates/values.tpl"} {
		if g.Nodes[k].Kind != "file" {
			t.Errorf("no bare file node for %s", k)
		}
	}
	for k, e := range g.Edges {
		if e.Src == ".::helm_release.remote" || e.Src == ".::null_resource.init" && e.Dst != "scripts/init.sh" && e.Dst != ".::var.prefix" {
			t.Errorf("unexpected edge %s", k)
		}
	}
	g.NoEdges(t,
		".::aws_s3_bucket.logs -references-> .::provider.aws", // the alias, not the default
		".::var.disks -references-> .::var.disks",             // validation refers to itself
		".::module.vpc -references-> modules/vpc::var.cidr",
		".::output.vpc_id -references-> modules/vpc::aws_vpc.this",
	)
	for k, e := range g.Edges {
		if e.Src == ".::module.consul" || e.Src == ".::module.private" {
			t.Errorf("remote module source gave edge %s", k)
		}
		if strings.Contains(e.Dst, "ebs_block_device") || strings.Contains(e.Dst, "self") || strings.Contains(e.Dst, "each") {
			t.Errorf("iterator or meta reference gave edge %s", k)
		}
	}
	// The web instance's edges: nothing beyond the ones above.
	n := 0
	for _, e := range g.Edges {
		if e.Src == ".::aws_instance.web" {
			n++
		}
	}
	if n != 6 {
		t.Errorf("aws_instance.web has %d edges, want 6", n)
		g.Dump(t)
	}

	for key, want := range map[string]struct{ sig, sum string }{
		".::aws_s3_bucket.logs": {`resource "aws_s3_bucket" "logs"`, "Access logs for the shop. Kept for ninety days."},
		".::aws_instance.web":   {`resource "aws_instance" "web"`, "The web server."},
		".::var.region":         {`variable "region" { type = string }`, "Where the shop runs."},
		".::var.prefix":         {`variable "prefix" { type = string }`, "Prefix for every name."},
		".::var.cidr":           {`variable "cidr"`, ""},
		".::var.disks":          {`variable "disks" { type = list(object({ size = number })) }`, ""},
		".::local.name":         {"local.name", "The common name prefix."},
		".::local.tags":         {"local.tags", ""},
		".::output.vpc_id":      {`output "vpc_id"`, "The VPC's ID."},
		".::module.vpc":         {`module "vpc"`, "Not a description: modules have no such argument, but it is kept."},
		".::provider.aws.west":  {`provider "aws"`, ""},
		".::data.aws_ami.base":  {`data "aws_ami" "base"`, ""},
	} {
		n := g.Nodes[key]
		if n.Signature != want.sig || n.Summary != want.sum {
			t.Errorf("%s: signature %q summary %q, want %q %q", key, n.Signature, n.Summary, want.sig, want.sum)
		}
	}
	for _, n := range g.Nodes {
		if strings.Contains(n.Signature+n.Summary, "s3cr3t") || strings.Contains(n.Signature+n.Summary, "token") {
			t.Errorf("%s leaks an attribute value: %q %q", n.Key, n.Signature, n.Summary)
		}
	}
	if a := g.Nodes[".::module.private"].Attrs; a != nil {
		t.Errorf("git source kept: %v", a)
	}
	if a := g.Nodes[".::module.consul"].Attrs; a["source"] != "hashicorp/consul/aws" {
		t.Errorf("registry source attrs %v", a)
	}
	if n := g.Nodes[".::aws_s3_bucket.logs"]; n.StartLine != 24 || n.EndLine != 28 || n.Name != "aws_s3_bucket.logs" || n.QualifiedName != "aws_s3_bucket.logs" {
		t.Errorf("logs bucket: %+v", n)
	}
	if n := g.Nodes[".::local.name"]; n.StartLine != 18 || n.EndLine != 18 {
		t.Errorf("local.name lines %d-%d", n.StartLine, n.EndLine)
	}
	if n := g.Nodes["main.tf"]; n.EndLine != 86 || n.Name != "main.tf" {
		t.Errorf("main.tf: %+v", n)
	}
	if g.NodeFile[".::module"] != "main.tf" || g.NodeFile["modules/vpc::module"] != "modules/vpc/main.tf" {
		t.Errorf("module nodes in %s and %s", g.NodeFile[".::module"], g.NodeFile["modules/vpc::module"])
	}
	if n := g.Nodes[".::module"]; n.Name != "root" {
		t.Errorf("root module name %q", n.Name)
	}
	if e := g.Edges[".::aws_instance.web -references-> .::aws_s3_bucket.logs"]; e.Line != 56 {
		t.Errorf("first reference to the bucket on line %d, want 56", e.Line)
	}
}

func run(t *testing.T, files map[string]string) ([]codegraph.File, []string) {
	t.Helper()
	fsys := fstest.MapFS{}
	for p, s := range files {
		fsys[p] = &fstest.MapFile{Data: []byte(s)}
	}
	out, warnings, err := terraform.Extractor{}.Extract(context.Background(), extract.Options{FS: fsys})
	if err != nil {
		t.Fatal(err)
	}
	return out, warnings
}

func TestMalformed(t *testing.T) {
	files, warnings := run(t, map[string]string{
		"a.tf":   "variable \"ok\" {}\nresource \"x\" \"y\" {\n  a = var.ok\n  b = ((\n}\n",
		"b.tf":   "}}}{{{ \"\n\x00",
		"c.tf":   "variable \"ok\" {}\n", // a duplicate: the first wins
		"big.tf": strings.Repeat("#", terraform.MaxSource+1),
		"d.tf":   "\xff\xfe",
	})
	if len(warnings) != 4 {
		t.Errorf("warnings %q, want one each for a.tf, b.tf, big.tf, d.tf", warnings)
	}
	keys := map[string]string{}
	for _, f := range files {
		for _, n := range f.Nodes {
			keys[n.Key] = f.Path
		}
	}
	if keys[".::var.ok"] != "a.tf" {
		t.Errorf("var.ok in %q, want a.tf", keys[".::var.ok"])
	}
	if _, ok := keys["big.tf"]; ok {
		t.Error("oversized file extracted")
	}
}

// Override files merge into the declaration, which keeps the node and its
// edges even when the override file sorts first.
func TestOverride(t *testing.T) {
	files, _ := run(t, map[string]string{
		"override.tf": "variable \"a\" {\n  default = local.x\n}\n",
		"vars.tf":     "locals {\n  x = 1\n}\nvariable \"a\" {}\noutput \"o\" {\n  value = var.a\n}\n",
	})
	where := map[string]string{}
	for _, f := range files {
		for _, n := range f.Nodes {
			where[n.Key] = f.Path
		}
	}
	if where[".::var.a"] != "vars.tf" || where[".::module"] != "override.tf" {
		t.Errorf("var.a in %q, module node in %q", where[".::var.a"], where[".::module"])
	}
	if len(files) != 2 || files[0].Path != "override.tf" {
		t.Errorf("files not sorted: %v", files)
	}
}

func TestNoTerraform(t *testing.T) {
	files, warnings := run(t, map[string]string{"main.go": "package main\n"})
	if len(files) != 0 || len(warnings) != 0 {
		t.Errorf("files %v warnings %v", files, warnings)
	}
}

// A local source that leaves the repository, or names a directory without
// .tf files, gives no imports edge; one into a sibling does.
func TestLocalSources(t *testing.T) {
	files, _ := run(t, map[string]string{
		"envs/prod/main.tf":   "module \"a\" {\n  source = \"../../../outside\"\n}\nmodule \"b\" {\n  source = \"../../none\"\n}\nmodule \"c\" {\n  source = \"../../modules/c/\"\n}\noutput \"o\" {\n  value = module.c[0].x\n}\n",
		"modules/c/x.tf":      "output \"x\" {\n  value = 1\n}\n",
		"modules/c/sub/y.txt": "",
	})
	var edges []string
	for _, f := range files {
		for _, e := range f.Edges {
			if e.Kind != "contains" {
				edges = append(edges, e.Src+" -"+e.Kind+"-> "+e.Dst)
			}
		}
	}
	want := []string{
		"envs/prod::module.c -imports-> modules/c::module",
		"envs/prod::output.o -references-> envs/prod::module.c",
		"envs/prod::output.o -references-> modules/c::output.x",
	}
	if strings.Join(edges, "\n") != strings.Join(want, "\n") {
		t.Errorf("edges\n%s\nwant\n%s", strings.Join(edges, "\n"), strings.Join(want, "\n"))
	}
}
