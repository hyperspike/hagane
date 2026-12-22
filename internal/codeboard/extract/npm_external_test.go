package extract_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
)

// npm external references (docs/decisions/reference-graphs.md): imports
// of packages package.json declares, and the uses of the names they bind,
// at the version package-lock.json pins; and a package's re-exports.
func TestNPMExternalRefs(t *testing.T) {
	root := writeTree(t, map[string]string{
		"package.json": `{"name": "app", "dependencies": {"lodash": "^4.17.0", "@acme/ui": "2.x"}, "devDependencies": {"vitest": "^1.0.0"}}`,
		"package-lock.json": `{"lockfileVersion": 3, "packages": {
  "": {"name": "app"},
  "node_modules/lodash": {"version": "4.17.21", "resolved": "https://registry.npmjs.org/lodash/-/lodash-4.17.21.tgz", "integrity": "sha512-aa"},
  "node_modules/@acme/ui": {"version": "2.3.0", "resolved": "https://npm.acme.example/@acme/ui/-/ui-2.3.0.tgz", "integrity": "sha512-bb",
    "dependencies": {"lodash": "^4.0.0"}},
  "node_modules/vitest": {"version": "1.6.0", "resolved": "https://registry.npmjs.org/vitest/-/vitest-1.6.0.tgz", "integrity": "sha512-cc", "dev": true}
}}`,
		"src/app.ts": `import { debounce } from "lodash";
import * as _ from "lodash";
import map from "lodash/fp/map";
import { Button } from "@acme/ui";
import fs from "node:fs";
import { helper } from "./helper";

export function run() {
  debounce(helper, 10);
  _.throttle(helper);
  map(helper);
  return new Button();
}
`,
		"src/helper.ts": "export function helper() {}\n",
	})
	g := extracttest.RunAll(t, root, languages.All()...)
	var got []string
	for _, f := range g.Files {
		for _, x := range f.ExternalRefs {
			got = append(got, strings.Join([]string{x.Src, x.Kind, x.Package, x.Version, x.Target}, " "))
		}
	}
	slices.Sort(got)
	for _, w := range []string{
		"src/app.ts imports lodash 4.17.21 .::debounce",
		"src/app.ts imports lodash 4.17.21 fp/map::default",
		"src/app.ts imports @acme/ui 2.3.0 .::Button",
		"src/app.ts::run calls lodash 4.17.21 .::debounce",
		"src/app.ts::run calls lodash 4.17.21 .::throttle",
		"src/app.ts::run calls lodash 4.17.21 fp/map::default",
		"src/app.ts::run calls @acme/ui 2.3.0 .::Button",
	} {
		if !slices.Contains(got, w) {
			t.Errorf("missing %q in\n%s", w, strings.Join(got, "\n"))
		}
	}
	for _, x := range got {
		if strings.Contains(x, "fs") || strings.Contains(x, "helper") {
			t.Errorf("unexpected %q", x)
		}
	}
	g.WantEdges(t, map[string]string{
		"package.json::app -imports-> dep:npm:lodash": codegraph.ProvenanceExtracted,
		"src/app.ts -imports-> dep:npm:lodash":        codegraph.ProvenanceExtracted,
	})
	if a := g.Nodes["dep:npm:@acme/ui"].Attrs; a["registry"] != "private" {
		t.Errorf("@acme/ui attrs %v: resolved from a private registry", a)
	}
	if err := codegraph.Validate(codegraph.IngestInput{Repo: "r", Ref: "main", Commit: strings.Repeat("a", 40),
		Extractor: "codeboard/1", Full: true, Files: g.Files}); err != nil {
		t.Fatal(err)
	}

	pkg := writeTree(t, map[string]string{
		"package.json": `{"name": "tinyui", "version": "1.0.0", "types": "index.d.ts"}`,
		"index.d.ts":   "export * from './button';\nexport { Panel as Box } from './panel';\nimport { theme } from './theme';\nexport { theme };\nexport default Button;\n",
		"button.d.ts":  "export declare class Button { click(): void }\n",
		"panel.d.ts":   "export declare function Panel(): void;\n",
		"theme.d.ts":   "export declare const theme: string;\n",
	})
	d := extracttest.RunAll(t, pkg, languages.All()...)
	re, _ := d.Nodes["index.d.ts"].Attrs["reexports"].([]any)
	var pairs []string
	for _, p := range re {
		a := p.([]any)
		pairs = append(pairs, a[0].(string)+" -> "+a[1].(string))
	}
	slices.Sort(pairs)
	for _, w := range []string{
		"file:index.d.ts::* -> file:button.d.ts::*",
		"file:index.d.ts::Box -> file:panel.d.ts::Panel",
		"file:index.d.ts::theme -> file:theme.d.ts::theme",
		"file:index.d.ts::default -> file:index.d.ts::Button",
	} {
		if !slices.Contains(pairs, w) {
			t.Errorf("missing re-export %q in %v", w, pairs)
		}
	}
}
