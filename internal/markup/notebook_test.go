package markup

import (
	"strings"
	"testing"
)

func TestNotebook(t *testing.T) {
	t.Parallel()
	src := `{"nbformat": 4, "nbformat_minor": 5, "metadata": {"language_info": {"name": "python"}},
	"cells": [
	 {"cell_type": "markdown", "source": ["# Title\n", "<script>alert(1)</script>\n", "\n", "*hi*"]},
	 {"cell_type": "code", "execution_count": 3, "source": "print('<b>')", "outputs": [
	   {"output_type": "stream", "name": "stdout", "text": ["<b>\n"]},
	   {"output_type": "display_data", "data": {"text/html": ["<script>x()</script>"], "text/plain": "obj"}},
	   {"output_type": "display_data", "data": {"application/javascript": "alert(2)"}},
	   {"output_type": "display_data", "data": {"image/png": "iVBORw0KGgo=\n"}},
	   {"output_type": "display_data", "data": {"image/svg+xml": ["<svg onload=\"x()\"></svg>"]}},
	   {"output_type": "error", "ename": "E", "evalue": "v", "traceback": ["\u001b[31mTraceback\u001b[0m"]}
	 ]},
	 {"cell_type": "code", "execution_count": null, "source": "", "outputs": []}
	]}`
	h, err := Notebook([]byte(src), Base{Owner: "acme", Repo: "w"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`<h1 id="user-content-title">Title</h1>`, `<em>hi</em>`, `[3]`, `class="language-python"`,
		`print(&#39;&lt;b&gt;&#39;)`, `<pre>&lt;b&gt;`, `<pre>obj</pre>`, `<pre>alert(2)</pre>`, `src="data:image/png;base64,iVBORw0KGgo="`,
		`src="data:image/svg+xml;base64,`, `<pre>Traceback</pre>`, `[ ]`} {
		if !strings.Contains(h, want) {
			t.Errorf("no %q in %s", want, h)
		}
	}
	for _, bad := range []string{"<script", "onload", "\x1b"} {
		if strings.Contains(h, bad) {
			t.Errorf("%q in %s", bad, h)
		}
	}
	for _, s := range []string{`{"nbformat": 3, "cells": []}`, `nope`, `{"nbformat": 4, "metadata": {"language_info": {"name": "\"><x"}}, "cells": [{"cell_type": "code", "source": "1"}]}`} {
		h, err := Notebook([]byte(s), Base{})
		if strings.HasPrefix(s, `{"nbf`) && strings.Contains(s, `"\"`) {
			if err != nil || strings.Contains(h, "<x") {
				t.Errorf("a bad language: %s %v", h, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("rendered %s", s)
		}
	}
}
