package reference

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"io/fs"
	"regexp"
	"slices"
	"strings"
)

// Licences (docs/design/sbom.md): the SPDX expression a dependency version
// declares, read from the archive the worker fetched anyway, so knowing it
// sends nothing more to a registry. Cargo.toml's license, package.json's,
// a wheel's or sdist's License-Expression (else its classifiers), a
// nuspec's <license type="expression">, a POM's <licenses>, and for Go,
// which declares none, the module's LICENSE file, classified by its text.
// What can't be read as SPDX is "", which an SBOM says as NOASSERTION:
// never a guess.

// spdxIDs are the licence ids taken as they are: those dependencies
// declare, from the SPDX list.
var spdxIDs = map[string]string{}

func init() {
	for _, id := range []string{
		"0BSD", "AFL-3.0", "AGPL-3.0-only", "AGPL-3.0-or-later", "Apache-1.1", "Apache-2.0", "Artistic-2.0", "BlueOak-1.0.0",
		"BSD-1-Clause", "BSD-2-Clause", "BSD-3-Clause", "BSD-3-Clause-Clear", "BSD-4-Clause", "BSL-1.0", "CC-BY-3.0", "CC-BY-4.0",
		"CC-BY-SA-4.0", "CC0-1.0", "CDDL-1.0", "CDDL-1.1", "CPL-1.0", "EPL-1.0", "EPL-2.0", "EUPL-1.1", "EUPL-1.2",
		"GPL-2.0-only", "GPL-2.0-or-later", "GPL-3.0-only", "GPL-3.0-or-later", "ISC", "LGPL-2.0-only", "LGPL-2.0-or-later",
		"LGPL-2.1-only", "LGPL-2.1-or-later", "LGPL-3.0-only", "LGPL-3.0-or-later", "MIT", "MIT-0", "MPL-1.1", "MPL-2.0",
		"MS-PL", "MS-RL", "NCSA", "ODbL-1.0", "OFL-1.1", "OpenSSL", "PostgreSQL", "PSF-2.0", "Python-2.0", "Ruby", "Unicode-3.0",
		"Unicode-DFS-2016", "Unlicense", "UPL-1.0", "W3C", "WTFPL", "X11", "Zlib", "ZPL-2.1",
		// Exceptions, after WITH.
		"LLVM-exception", "Classpath-exception-2.0", "GCC-exception-3.1",
	} {
		spdxIDs[strings.ToLower(id)] = id
	}
	// Ids SPDX has deprecated, as packages still write them.
	for old, id := range map[string]string{
		"GPL-2.0": "GPL-2.0-only", "GPL-2.0+": "GPL-2.0-or-later", "GPL-3.0": "GPL-3.0-only", "GPL-3.0+": "GPL-3.0-or-later",
		"LGPL-2.1": "LGPL-2.1-only", "LGPL-2.1+": "LGPL-2.1-or-later", "LGPL-3.0": "LGPL-3.0-only", "LGPL-3.0+": "LGPL-3.0-or-later",
		"AGPL-3.0": "AGPL-3.0-only", "LGPL-2.0": "LGPL-2.0-only",
	} {
		spdxIDs[strings.ToLower(old)] = id
	}
}

// licenceNames are licence names as POMs, classifiers and old package
// files write them, lower case, without punctuation.
var licenceNames = map[string]string{
	"apache 2": "Apache-2.0", "apache 20": "Apache-2.0", "apache license 20": "Apache-2.0", "apache license version 20": "Apache-2.0",
	"the apache license version 20": "Apache-2.0", "the apache software license version 20": "Apache-2.0", "apache software license": "Apache-2.0",
	"apache software license 20": "Apache-2.0", "asl 20": "Apache-2.0", "apache2": "Apache-2.0",
	"mit": "MIT", "mit license": "MIT", "the mit license": "MIT", "expat": "MIT", "mit no attribution": "MIT-0",
	"bsd 2clause": "BSD-2-Clause", "bsd 2clause license": "BSD-2-Clause", "simplified bsd license": "BSD-2-Clause", "freebsd": "BSD-2-Clause",
	"bsd 3clause": "BSD-3-Clause", "bsd 3clause license": "BSD-3-Clause", "new bsd license": "BSD-3-Clause", "the bsd 3clause license": "BSD-3-Clause",
	"modified bsd license": "BSD-3-Clause", "revised bsd license": "BSD-3-Clause", "eclipse public license 10": "EPL-1.0",
	"eclipse public license v10": "EPL-1.0", "eclipse public license 20": "EPL-2.0", "eclipse public license v 20": "EPL-2.0",
	"eclipse public license v20": "EPL-2.0", "mozilla public license 20": "MPL-2.0", "mozilla public license 20 mpl 20": "MPL-2.0",
	"isc license": "ISC", "isc license iscl": "ISC", "the unlicense": "Unlicense", "unlicense": "Unlicense",
	"boost software license 10": "BSL-1.0", "zlib license": "Zlib", "the zlib license": "Zlib", "public domain": "",
	"gnu general public license v2 gplv2": "GPL-2.0-only", "gnu general public license v3 gplv3": "GPL-3.0-only",
	"gnu lesser general public license v21": "LGPL-2.1-only", "gnu lesser general public license v3 lgplv3": "LGPL-3.0-only",
	"gnu library or lesser general public license lgpl": "", "gnu affero general public license v3": "AGPL-3.0-only",
	"python software foundation license": "PSF-2.0", "universal permissive license 10": "UPL-1.0", "cc0 10 universal": "CC0-1.0",
	"common development and distribution license 10": "CDDL-1.0", "cddl 11": "CDDL-1.1", "eclipse distribution license v 10": "BSD-3-Clause",
	"edl 10": "BSD-3-Clause",
}

var notWord = regexp.MustCompile(`[^a-z0-9 ]+`)

// byName is a licence's SPDX id by its name, or "".
func byName(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	if id, ok := spdxIDs[n]; ok {
		return id
	}
	n = strings.Join(strings.Fields(notWord.ReplaceAllString(strings.ReplaceAll(n, "-", ""), "")), " ")
	return licenceNames[n]
}

var spdxToken = regexp.MustCompile(`\(|\)|[A-Za-z0-9.+-]+`)

// SPDXExpression is expr as an SPDX expression with ids in their own
// case, or "" when it isn't one: an id not known here, or a name ("BSD").
// "/" between ids, as old Cargo.toml files write, is OR.
func SPDXExpression(expr string) string {
	expr = strings.TrimSpace(strings.ReplaceAll(expr, "/", " OR "))
	if expr == "" || len(expr) > 500 {
		return ""
	}
	toks := spdxToken.FindAllString(expr, -1)
	if strings.Join(toks, "") != strings.Join(strings.Fields(expr), "") {
		return "" // characters that are no part of an expression
	}
	var out []string
	depth, operand := 0, false
	for _, t := range toks {
		switch u := strings.ToUpper(t); {
		case t == "(":
			if operand {
				return ""
			}
			depth++
			out = append(out, t)
		case t == ")":
			if !operand || depth == 0 {
				return ""
			}
			depth--
			out = append(out, t)
		case u == "AND" || u == "OR" || u == "WITH":
			if !operand {
				return ""
			}
			operand = false
			out = append(out, u)
		default:
			if operand {
				return ""
			}
			id, ok := spdxIDs[strings.ToLower(t)]
			if !ok && strings.HasPrefix(t, "LicenseRef-") {
				id, ok = t, true
			}
			if !ok {
				return ""
			}
			operand = true
			out = append(out, id)
		}
	}
	if !operand || depth != 0 {
		return ""
	}
	s := strings.Join(out, " ")
	return strings.ReplaceAll(strings.ReplaceAll(s, "( ", "("), " )", ")")
}

// oneOf is ids joined with OR, sorted and once each, or "" if any is
// unknown.
func oneOf(ids []string) string {
	if len(ids) == 0 || slices.Contains(ids, "") {
		return ""
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) == 1 {
		return ids[0]
	}
	return "(" + strings.Join(ids, " OR ") + ")"
}

// cargoLicence reads [package] license from Cargo.toml.
func cargoLicence(toml []byte) string {
	section := ""
	for _, line := range strings.Split(string(toml), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			section = strings.Trim(line, "[] ")
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if section == "package" && ok && strings.TrimSpace(k) == "license" {
			return SPDXExpression(strings.Trim(strings.TrimSpace(v), `"'`))
		}
	}
	return ""
}

// npmLicence reads package.json's license: an expression, the old
// {"type": ...} or a list of them (any of which).
func npmLicence(pkg []byte) string {
	var doc struct {
		License  json.RawMessage   `json:"license"`
		Licenses []json.RawMessage `json:"licenses"`
	}
	if json.Unmarshal(pkg, &doc) != nil {
		return ""
	}
	one := func(raw json.RawMessage) string {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			if id := SPDXExpression(s); id != "" {
				return id
			}
			return byName(s)
		}
		var t struct{ Type string }
		if json.Unmarshal(raw, &t) == nil {
			return byName(t.Type)
		}
		return ""
	}
	if len(doc.License) > 0 {
		return one(doc.License)
	}
	var ids []string
	for _, l := range doc.Licenses {
		ids = append(ids, one(l))
	}
	return oneOf(ids)
}

// pypiLicence reads a wheel's METADATA or an sdist's PKG-INFO:
// License-Expression (PEP 639), else the OSI classifiers, else a License
// field that's an expression itself.
func pypiLicence(files map[string][]byte) string {
	var meta []byte
	for p, b := range files {
		dir, base := p[:strings.LastIndex(p, "/")+1], p[strings.LastIndex(p, "/")+1:]
		if base == "METADATA" && strings.Count(dir, "/") == 1 && strings.HasSuffix(dir, ".dist-info/") || p == "PKG-INFO" {
			meta = b
			break
		}
	}
	if meta == nil {
		return ""
	}
	head, _, _ := bytes.Cut(meta, []byte("\n\n")) // the headers; then the description
	var field string
	var classifiers []string
	for _, line := range strings.Split(string(head), "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch strings.ToLower(k) {
		case "license-expression":
			return SPDXExpression(v)
		case "license":
			field = v
		case "classifier":
			if c, ok := strings.CutPrefix(v, "License :: OSI Approved :: "); ok {
				classifiers = append(classifiers, byName(c))
			}
		}
	}
	if len(classifiers) > 0 {
		return oneOf(classifiers)
	}
	return SPDXExpression(field)
}

// nuspecLicence reads <license type="expression"> from the package's nuspec.
func nuspecLicence(files map[string][]byte) string {
	for p, b := range files {
		if strings.Contains(p, "/") || !strings.HasSuffix(strings.ToLower(p), ".nuspec") {
			continue
		}
		var doc struct {
			Metadata struct {
				License struct {
					Type  string `xml:"type,attr"`
					Value string `xml:",chardata"`
				} `xml:"license"`
			} `xml:"metadata"`
		}
		if xml.Unmarshal(b, &doc) != nil || doc.Metadata.License.Type != "expression" {
			return ""
		}
		return SPDXExpression(doc.Metadata.License.Value)
	}
	return ""
}

// pomLicence reads a POM's <licenses>: any of them, by name. A licence
// only its parent POM states isn't known here.
func pomLicence(pom []byte) string {
	var doc struct {
		Licenses []struct {
			Name string `xml:"name"`
		} `xml:"licenses>license"`
	}
	if xml.Unmarshal(pom, &doc) != nil {
		return ""
	}
	var ids []string
	for _, l := range doc.Licenses {
		ids = append(ids, byName(l.Name))
	}
	return oneOf(ids)
}

// licenceFiles are a Go module's licence files, at its root.
var licenceFiles = regexp.MustCompile(`(?i)^(licen[cs]e|copying|unlicense)(\.(md|txt|rst))?$`)

// goLicence classifies the licence files at a module's root; "" when
// there are none, or one isn't recognised.
func goLicence(fsys fs.FS) string {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return ""
	}
	var ids []string
	for _, e := range entries {
		if e.IsDir() || !licenceFiles.MatchString(e.Name()) {
			continue
		}
		b, err := fs.ReadFile(fsys, e.Name())
		if err != nil || len(b) > 256<<10 {
			return ""
		}
		ids = append(ids, ClassifyLicence(b))
	}
	if len(ids) == 0 {
		return ""
	}
	if slices.Contains(ids, "") {
		return ""
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	return strings.Join(ids, " AND ") // each file's terms apply
}

// licenceTexts recognise a licence by phrases its text has, each lower
// case with spaces collapsed; the first whose phrases all appear wins, so
// the more specific come first.
var licenceTexts = []struct {
	id      string
	phrases []string
}{
	{"AGPL-3.0-only", []string{"gnu affero general public license", "version 3"}},
	{"LGPL-3.0-only", []string{"gnu lesser general public license", "version 3"}},
	{"LGPL-2.1-only", []string{"gnu lesser general public license", "version 2.1"}},
	{"GPL-3.0-only", []string{"gnu general public license", "version 3, 29 june 2007"}},
	{"GPL-2.0-only", []string{"gnu general public license", "version 2, june 1991"}},
	{"MPL-2.0", []string{"mozilla public license version 2.0"}},
	{"Apache-2.0", []string{"apache license", "version 2.0", "terms and conditions for use, reproduction, and distribution"}},
	{"EPL-2.0", []string{"eclipse public license - v 2.0"}},
	{"BSL-1.0", []string{"boost software license - version 1.0"}},
	{"Unlicense", []string{"this is free and unencumbered software released into the public domain"}},
	{"CC0-1.0", []string{"creative commons legal code", "cc0 1.0 universal"}},
	{"BSD-3-Clause", []string{"redistribution and use in source and binary forms", "neither the name of", "this software is provided by the copyright holders and contributors \"as is\""}},
	{"BSD-3-Clause", []string{"redistribution and use in source and binary forms", "names of its contributors may be used to endorse or promote products"}},
	{"BSD-2-Clause", []string{"redistribution and use in source and binary forms", "redistributions in binary form must reproduce", "this software is provided by"}},
	{"MIT-0", []string{"permission is hereby granted, free of charge", "to do so.", "the software is provided \"as is\""}},
	{"MIT", []string{"permission is hereby granted, free of charge, to any person obtaining a copy", "the above copyright notice and this permission notice shall be included"}},
	{"ISC", []string{"permission to use, copy, modify, and/or distribute this software for any purpose with or without fee is hereby granted"}},
	{"Zlib", []string{"this software is provided 'as-is', without any express or implied warranty", "altered source versions must be plainly marked as such"}},
}

// ClassifyLicence is the SPDX id of a licence file's text, or "": the
// recognised licence must be all the file says, more or less, so a
// licence with added terms isn't mistaken for the plain one.
func ClassifyLicence(text []byte) string {
	t := strings.Join(strings.Fields(strings.ToLower(string(text))), " ")
	t = strings.NewReplacer("“", `"`, "”", `"`, "‘", "'", "’", "'").Replace(t)
	for _, l := range licenceTexts {
		all := true
		for _, p := range l.phrases {
			if !strings.Contains(t, p) {
				all = false
				break
			}
		}
		if !all {
			continue
		}
		// MIT-0 drops MIT's condition; tell them apart.
		if l.id == "MIT-0" && strings.Contains(t, "the above copyright notice and this permission notice shall be included") {
			continue
		}
		// A file of several licences, or with terms of its own, is
		// longer than the licence it starts with.
		if limit := map[string]int{"MIT": 1600, "ISC": 1200, "BSD-2-Clause": 1800, "BSD-3-Clause": 2200, "Zlib": 1400, "MIT-0": 1300}[l.id]; limit > 0 && len(t) > limit {
			return ""
		}
		return l.id
	}
	return ""
}
