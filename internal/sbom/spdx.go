package sbom

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// SPDX is the doc as an SPDX 2.3 JSON document: a package for the repo,
// which the document describes, one per dependency version, and
// DEPENDS_ON relationships (DEV_DEPENDENCY_OF for those only for
// development or the build). A version's declared licence is
// licenseDeclared, NOASSERTION when it isn't known; none is concluded.
func SPDX(d Doc) ([]byte, error) {
	comps, byKey := d.components()
	type checksum struct {
		Algorithm string `json:"algorithm"`
		Value     string `json:"checksumValue"`
	}
	type extRef struct {
		Category string `json:"referenceCategory"`
		Type     string `json:"referenceType"`
		Locator  string `json:"referenceLocator"`
	}
	type pkg struct {
		ID               string     `json:"SPDXID"`
		Name             string     `json:"name"`
		Version          string     `json:"versionInfo,omitempty"`
		Download         string     `json:"downloadLocation"`
		FilesAnalyzed    bool       `json:"filesAnalyzed"`
		LicenseConcluded string     `json:"licenseConcluded"`
		LicenseDeclared  string     `json:"licenseDeclared"`
		Copyright        string     `json:"copyrightText"`
		Purpose          string     `json:"primaryPackagePurpose,omitempty"`
		Checksums        []checksum `json:"checksums,omitempty"`
		ExternalRefs     []extRef   `json:"externalRefs,omitempty"`
		Comment          string     `json:"comment,omitempty"`
	}
	type rel struct {
		From string `json:"spdxElementId"`
		Type string `json:"relationshipType"`
		To   string `json:"relatedSpdxElement"`
	}
	const none = "NOASSERTION"
	root := pkg{ID: "SPDXRef-Repo", Name: d.Repo, Version: d.Commit, Download: none, LicenseConcluded: none,
		LicenseDeclared: none, Copyright: none, Purpose: "APPLICATION", Comment: "Branch " + d.Ref + "."}
	if d.URL != "" {
		root.Download = "git+" + d.URL + "@" + d.Commit
	}
	out := struct {
		Version       string         `json:"spdxVersion"`
		DataLicense   string         `json:"dataLicense"`
		ID            string         `json:"SPDXID"`
		Name          string         `json:"name"`
		Namespace     string         `json:"documentNamespace"`
		CreationInfo  map[string]any `json:"creationInfo"`
		Packages      []pkg          `json:"packages"`
		Relationships []rel          `json:"relationships"`
	}{Version: "SPDX-2.3", DataLicense: "CC0-1.0", ID: "SPDXRef-DOCUMENT", Name: d.Repo + "@" + d.Commit,
		Namespace:    strings.TrimSuffix(d.URL, "/") + "/sbom/spdx/" + d.Commit + "-" + d.serial("spdx").String(),
		CreationInfo: map[string]any{"created": d.Created.UTC().Format(time.RFC3339), "creators": []string{"Tool: hagane-" + d.Tool}},
		Packages:     []pkg{root}, Relationships: []rel{{"SPDXRef-DOCUMENT", "DESCRIBES", root.ID}}}
	ids := make([]string, len(comps))
	for i, c := range comps {
		ids[i] = fmt.Sprintf("SPDXRef-Package-%d", i+1)
		declared := none
		if c.licence != "" {
			declared = c.licence
		}
		p := pkg{ID: ids[i], Name: c.name, Version: c.version, Download: none, LicenseConcluded: none, LicenseDeclared: declared,
			Copyright: none, Purpose: "LIBRARY", ExternalRefs: []extRef{{"PACKAGE-MANAGER", "purl", c.purl}}}
		for _, h := range c.hashes {
			p.Checksums = append(p.Checksums, checksum{strings.ReplaceAll(h.Alg, "-", ""), h.Hex})
		}
		var notes []string
		if c.dep.Direct {
			notes = append(notes, "direct")
		}
		if len(c.dep.Scopes) > 0 {
			notes = append(notes, "scope "+strings.Join(c.dep.Scopes, ", "))
		}
		if c.dep.Registry != "" {
			notes = append(notes, c.dep.Registry+" registry")
		}
		if len(notes) > 0 {
			p.Comment = strings.Join(notes, "; ") + "."
		}
		out.Packages = append(out.Packages, p)
	}
	var rels []rel
	for i, c := range comps {
		if !c.dep.Direct {
			continue
		}
		switch Scope(c.dep) {
		case "required":
			rels = append(rels, rel{root.ID, "DEPENDS_ON", ids[i]})
		case "optional":
			rels = append(rels, rel{ids[i], "DEV_DEPENDENCY_OF", root.ID})
		}
	}
	for _, e := range d.Edges {
		for _, i := range byKey[e.From] {
			for _, j := range byKey[e.To] {
				rels = append(rels, rel{ids[i], "DEPENDS_ON", ids[j]})
			}
		}
	}
	slices.SortFunc(rels, func(a, b rel) int {
		return strings.Compare(a.From+" "+a.Type+" "+a.To, b.From+" "+b.Type+" "+b.To)
	})
	out.Relationships = append(out.Relationships, slices.Compact(rels)...)
	return json.MarshalIndent(out, "", "  ")
}
