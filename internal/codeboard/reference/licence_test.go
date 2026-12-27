package reference

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestSPDXExpression(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"MIT":                                  "MIT",
		"mit":                                  "MIT",
		"MIT OR Apache-2.0":                    "MIT OR Apache-2.0",
		"MIT/Apache-2.0":                       "MIT OR Apache-2.0",
		"(MIT or apache-2.0) AND BSD-3-Clause": "(MIT OR Apache-2.0) AND BSD-3-Clause",
		"Apache-2.0 WITH LLVM-exception":       "Apache-2.0 WITH LLVM-exception",
		"GPL-2.0+":                             "GPL-2.0-or-later",
		"LicenseRef-Acme":                      "LicenseRef-Acme",
		"BSD":                                  "",
		"MIT AND":                              "",
		"(MIT":                                 "",
		"MIT Apache-2.0":                       "",
		"Apache License 2.0":                   "",
		"SEE LICENSE IN LICENSE.txt":           "",
		"":                                     "",
	} {
		if got := SPDXExpression(in); got != want {
			t.Errorf("SPDXExpression(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDeclaredLicences(t *testing.T) {
	t.Parallel()
	if got := cargoLicence([]byte("[package]\nname = \"x\"\nlicense = \"MIT/Apache-2.0\"\n[dependencies]\nlicense = \"no\"\n")); got != "MIT OR Apache-2.0" {
		t.Errorf("cargo: %q", got)
	}
	for in, want := range map[string]string{
		`{"license":"ISC"}`:                                   "ISC",
		`{"license":{"type":"MIT"}}`:                          "MIT",
		`{"licenses":[{"type":"MIT"},{"type":"Apache 2.0"}]}`: "(Apache-2.0 OR MIT)",
		`{"license":"SEE LICENSE IN LICENSE"}`:                "",
		`{"license":"UNLICENSED"}`:                            "",
	} {
		if got := npmLicence([]byte(in)); got != want {
			t.Errorf("npm %s: %q, want %q", in, got, want)
		}
	}
	meta := func(h string) map[string][]byte {
		return map[string][]byte{"x-1.0.dist-info/METADATA": []byte("Metadata-Version: 2.4\nName: x\n" + h + "\n\nLicense: MIT is mentioned in the description\n")}
	}
	for h, want := range map[string]string{
		"License-Expression: BSD-3-Clause":                               "BSD-3-Clause",
		"Classifier: License :: OSI Approved :: MIT License":             "MIT",
		"Classifier: License :: OSI Approved :: Apache Software License": "Apache-2.0",
		"License: Apache-2.0":                                            "Apache-2.0",
		"License: Copyright Acme, all rights reserved":                   "",
	} {
		if got := pypiLicence(meta(h)); got != want {
			t.Errorf("pypi %s: %q, want %q", h, got, want)
		}
	}
	nuspec := `<?xml version="1.0"?><package xmlns="http://schemas.microsoft.com/packaging/2013/05/nuspec.xsd"><metadata><id>X</id><license type="expression">MIT</license></metadata></package>`
	if got := nuspecLicence(map[string][]byte{"X.nuspec": []byte(nuspec)}); got != "MIT" {
		t.Errorf("nuspec: %q", got)
	}
	if got := nuspecLicence(map[string][]byte{"X.nuspec": []byte(strings.Replace(nuspec, `type="expression">MIT`, `type="file">LICENSE.txt`, 1))}); got != "" {
		t.Errorf("nuspec file: %q", got)
	}
	pom := `<project><licenses><license><name>The Apache Software License, Version 2.0</name></license></licenses></project>`
	if got := pomLicence([]byte(pom)); got != "Apache-2.0" {
		t.Errorf("pom: %q", got)
	}
	if got := pomLicence([]byte(`<project><licenses><license><name>Acme Proprietary</name></license></licenses></project>`)); got != "" {
		t.Errorf("pom unknown: %q", got)
	}
}

const mitText = `MIT License

Copyright (c) 2020 Someone

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
`

const bsd3Text = `Copyright (c) 2009 The Go Authors. All rights reserved.

Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions are
met:

   * Redistributions of source code must retain the above copyright
notice, this list of conditions and the following disclaimer.
   * Redistributions in binary form must reproduce the above
copyright notice, this list of conditions and the following disclaimer
in the documentation and/or other materials provided with the
distribution.
   * Neither the name of Google LLC nor the names of its
contributors may be used to endorse or promote products derived from
this software without specific prior written permission.

THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS
"AS IS" AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT
LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR
A PARTICULAR PURPOSE ARE DISCLAIMED.
`

func TestClassifyLicence(t *testing.T) {
	t.Parallel()
	if got := ClassifyLicence([]byte(mitText)); got != "MIT" {
		t.Errorf("MIT: %q", got)
	}
	if got := ClassifyLicence([]byte(bsd3Text)); got != "BSD-3-Clause" {
		t.Errorf("BSD-3-Clause: %q", got)
	}
	apache := "Apache License\nVersion 2.0, January 2004\nhttp://www.apache.org/licenses/\n\nTERMS AND CONDITIONS FOR USE, REPRODUCTION, AND DISTRIBUTION\n\n1. Definitions." + strings.Repeat(" More terms.", 500)
	if got := ClassifyLicence([]byte(apache)); got != "Apache-2.0" {
		t.Errorf("Apache-2.0: %q", got)
	}
	// MIT with terms of its own isn't MIT.
	if got := ClassifyLicence([]byte(mitText + strings.Repeat("\nYou may not use this for evil, and other terms follow.", 40))); got != "" {
		t.Errorf("MIT and more: %q", got)
	}
	if got := ClassifyLicence([]byte("All rights reserved.")); got != "" {
		t.Errorf("proprietary: %q", got)
	}
	fsys := fstest.MapFS{"LICENSE": {Data: []byte(mitText)}, "go.mod": {Data: []byte("module x")}}
	if got := goLicence(fsys); got != "MIT" {
		t.Errorf("a module: %q", got)
	}
	fsys["LICENSE.md"] = &fstest.MapFile{Data: []byte(bsd3Text)}
	if got := goLicence(fsys); got != "BSD-3-Clause AND MIT" {
		t.Errorf("two files: %q", got)
	}
	fsys["COPYING"] = &fstest.MapFile{Data: []byte("Some licence nobody knows.")}
	if got := goLicence(fsys); got != "" {
		t.Errorf("one unknown: %q", got)
	}
}
