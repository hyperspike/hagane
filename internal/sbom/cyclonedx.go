package sbom

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// CycloneDX is the doc as a CycloneDX 1.6 JSON BOM: a component per
// dependency version, the repo as the metadata's component, and the
// dependency graph from the repo to its direct dependencies and between
// dependencies.
func CycloneDX(d Doc) ([]byte, error) {
	return cycloneDX(d, "cyclonedx", nil)
}

// cycloneDX is CycloneDX, with vulns as the BOM's vulnerabilities when
// they aren't nil, under the serial of format.
func cycloneDX(d Doc, format string, vulns *[]cdxVuln) ([]byte, error) {
	comps, byKey := d.components()
	type hash struct {
		Alg     string `json:"alg"`
		Content string `json:"content"`
	}
	type prop struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	type comp struct {
		Type       string `json:"type"`
		BOMRef     string `json:"bom-ref"`
		Name       string `json:"name"`
		Group      string `json:"group,omitempty"`
		Version    string `json:"version,omitempty"`
		Scope      string `json:"scope,omitempty"`
		PURL       string `json:"purl,omitempty"`
		Hashes     []hash `json:"hashes,omitempty"`
		Licenses   []any  `json:"licenses,omitempty"`
		Properties []prop `json:"properties,omitempty"`
	}
	type dep struct {
		Ref       string   `json:"ref"`
		DependsOn []string `json:"dependsOn"`
	}
	root := comp{Type: "application", BOMRef: "repo:" + d.Repo, Name: d.Repo, Version: d.Commit,
		Properties: []prop{{"hagane:ref", d.Ref}}}
	out := struct {
		Format       string     `json:"bomFormat"`
		Spec         string     `json:"specVersion"`
		Serial       string     `json:"serialNumber"`
		Version      int        `json:"version"`
		Metadata     any        `json:"metadata"`
		Components   []comp     `json:"components"`
		Dependencies []dep      `json:"dependencies"`
		Vulns        *[]cdxVuln `json:"vulnerabilities,omitempty"`
	}{Format: "CycloneDX", Spec: "1.6", Serial: "urn:uuid:" + d.serial(format).String(), Version: 1,
		Components: []comp{}, Dependencies: []dep{}, Vulns: vulns}
	out.Metadata = map[string]any{
		"timestamp":  d.Created.UTC().Format(time.RFC3339),
		"tools":      map[string]any{"components": []map[string]string{{"type": "application", "name": "hagane", "version": d.Tool}}},
		"component":  root,
		"lifecycles": []map[string]string{{"phase": "build"}},
	}
	if vulns != nil && d.Truncated {
		out.Metadata.(map[string]any)["properties"] = []prop{{"hagane:vulnerabilities-truncated", "true"}}
	}
	for _, c := range comps {
		x := comp{Type: "library", BOMRef: c.ref, Name: c.name, Version: c.version, Scope: Scope(c.dep), PURL: c.purl}
		if c.dep.Ecosystem == "maven" {
			if g, a, ok := strings.Cut(c.name, ":"); ok {
				x.Group, x.Name = g, a
			}
		}
		for _, h := range c.hashes {
			x.Hashes = append(x.Hashes, hash{h.Alg, h.Hex})
		}
		if c.licence != "" {
			// An id alone is a license; anything else an expression.
			if strings.ContainsAny(c.licence, " ()") {
				x.Licenses = []any{map[string]string{"expression": c.licence, "acknowledgement": "declared"}}
			} else {
				x.Licenses = []any{map[string]any{"license": map[string]string{"id": c.licence, "acknowledgement": "declared"}}}
			}
		}
		x.Properties = append(x.Properties, prop{"hagane:ecosystem", c.dep.Ecosystem})
		if c.dep.Direct {
			x.Properties = append(x.Properties, prop{"hagane:direct", "true"})
		}
		for _, s := range c.dep.Scopes {
			x.Properties = append(x.Properties, prop{"hagane:scope", s})
		}
		if c.dep.VersionFrom != "" && c.version != "" {
			x.Properties = append(x.Properties, prop{"hagane:version-source", c.dep.VersionFrom})
		}
		if c.dep.Registry != "" {
			x.Properties = append(x.Properties, prop{"hagane:registry", c.dep.Registry})
		}
		out.Components = append(out.Components, x)
	}
	// The graph: the repo on its direct dependencies, and each component
	// on every version of what its dependency depends on (the graph knows
	// dependencies, not which version needs which).
	on := map[string][]string{}
	for _, c := range comps {
		if c.dep.Direct && Scope(c.dep) != "excluded" {
			on[root.BOMRef] = append(on[root.BOMRef], c.ref)
		}
	}
	for _, e := range d.Edges {
		for _, i := range byKey[e.From] {
			for _, j := range byKey[e.To] {
				on[comps[i].ref] = append(on[comps[i].ref], comps[j].ref)
			}
		}
	}
	refs := append([]string{root.BOMRef}, func() []string {
		var r []string
		for _, c := range comps {
			r = append(r, c.ref)
		}
		return r
	}()...)
	for _, r := range refs {
		ds := on[r]
		slices.Sort(ds)
		ds = slices.Compact(ds)
		if ds == nil {
			ds = []string{}
		}
		out.Dependencies = append(out.Dependencies, dep{Ref: r, DependsOn: ds})
	}
	return json.MarshalIndent(out, "", "  ")
}
