package markup

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// MaxNotebook is the largest notebook rendered (docs/design/everyday.md, 12).
const MaxNotebook = 10 << 20

// IsNotebook says whether a file is rendered as a Jupyter notebook.
func IsNotebook(p string) bool { return strings.EqualFold(path.Ext(p), ".ipynb") }

// ErrNotNotebook is a file that isn't a notebook this renders (nbformat 4).
var ErrNotNotebook = errors.New("markup: not a version 4 notebook")

// A notebook as nbformat 4 keeps it; a multiline string is a string or a
// list of them.
type notebook struct {
	Format   int `json:"nbformat"`
	Metadata struct {
		Kernel struct {
			Language string `json:"language"`
		} `json:"kernelspec"`
		Language struct {
			Name string `json:"name"`
		} `json:"language_info"`
	} `json:"metadata"`
	Cells []struct {
		Type    string    `json:"cell_type"`
		Source  multiline `json:"source"`
		Count   *int      `json:"execution_count"`
		Outputs []struct {
			Type      string               `json:"output_type"`
			Name      string               `json:"name"`
			Text      multiline            `json:"text"`
			Data      map[string]multiline `json:"data"`
			Ename     string               `json:"ename"`
			Evalue    string               `json:"evalue"`
			Traceback []string             `json:"traceback"`
		} `json:"outputs"`
	} `json:"cells"`
}

type multiline string

func (m *multiline) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*m = multiline(s)
		return nil
	}
	var xs []string
	if err := json.Unmarshal(b, &xs); err != nil {
		// A JSON output (application/json and the like): not shown.
		*m = ""
		return nil //nolint:nilerr // only text is rendered
	}
	*m = multiline(strings.Join(xs, ""))
	return nil
}

var (
	ansi   = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	langOK = regexp.MustCompile(`^[\w+#.-]+$`)
)

// images, in the order an output's is chosen; SVG only ever as an image.
var images = []string{"image/png", "image/jpeg", "image/svg+xml"}

// Notebook renders a Jupyter notebook to safe HTML: Markdown cells as
// Render does them, code cells as code, and of their outputs text, errors
// and PNG, JPEG or SVG images. HTML and JavaScript outputs are shown as
// their source text, never run; other kinds are left out.
func Notebook(src []byte, b Base) (string, error) {
	if len(src) > MaxNotebook {
		return "", ErrNotNotebook
	}
	var nb notebook
	if err := json.Unmarshal(src, &nb); err != nil || nb.Format != 4 {
		return "", ErrNotNotebook
	}
	lang := nb.Metadata.Language.Name
	if lang == "" {
		lang = nb.Metadata.Kernel.Language
	}
	if !langOK.MatchString(lang) {
		lang = ""
	}
	var out bytes.Buffer
	out.WriteString(`<div class="notebook">`)
	for _, c := range nb.Cells {
		switch c.Type {
		case "markdown":
			h, err := Render([]byte(c.Source), b)
			if err != nil {
				return "", err
			}
			out.WriteString(`<div class="nb-cell nb-markdown">` + h + `</div>`)
		case "code":
			out.WriteString(`<div class="nb-cell nb-code"><div class="nb-in"><span class="nb-prompt">`)
			if c.Count != nil {
				out.WriteString("[" + strconv.Itoa(*c.Count) + "]")
			} else {
				out.WriteString("[ ]")
			}
			out.WriteString(`</span><pre><code`)
			if lang != "" {
				out.WriteString(` class="language-` + lang + `"`)
			}
			out.WriteString(`>` + html.EscapeString(string(c.Source)) + `</code></pre></div>`)
			for _, o := range c.Outputs {
				out.WriteString(output(o.Type, o.Name, string(o.Text), o.Data, o.Ename, o.Evalue, o.Traceback, b))
			}
			out.WriteString(`</div>`)
		default: // raw cells, and anything newer: their text
			out.WriteString(`<div class="nb-cell nb-raw"><pre>` + html.EscapeString(string(c.Source)) + `</pre></div>`)
		}
	}
	out.WriteString(`</div>`)
	return out.String(), nil
}

func output(kind, stream, text string, data map[string]multiline, ename, evalue string, tb []string, b Base) string {
	pre := func(cls, s string) string {
		return `<div class="nb-out ` + cls + `"><pre>` + html.EscapeString(ansi.ReplaceAllString(s, "")) + `</pre></div>`
	}
	switch kind {
	case "stream":
		if stream == "stderr" {
			return pre("nb-stderr", text)
		}
		return pre("nb-stdout", text)
	case "error":
		s := strings.Join(tb, "\n")
		if s == "" {
			s = ename + ": " + evalue
		}
		return pre("nb-error", s)
	case "execute_result", "display_data":
		for _, t := range images {
			if d, ok := data[t]; ok {
				if img := image(t, string(d)); img != "" {
					return `<div class="nb-out nb-image">` + img + `</div>`
				}
			}
		}
		if d, ok := data["text/markdown"]; ok {
			if h, err := Render([]byte(d), b); err == nil {
				return `<div class="nb-out nb-markdown">` + h + `</div>`
			}
		}
		for _, t := range []string{"text/plain", "text/latex", "text/html", "application/javascript"} {
			if d, ok := data[t]; ok {
				return pre("nb-result", string(d))
			}
		}
	}
	return ""
}

// image is an <img> of a data URL, if d is the base64 of one (SVG as its
// text, which Jupyter keeps unencoded).
func image(t, d string) string {
	var raw []byte
	if t == "image/svg+xml" {
		raw = []byte(d)
	} else {
		var err error
		if raw, err = base64.StdEncoding.DecodeString(strings.Join(strings.Fields(d), "")); err != nil {
			return ""
		}
	}
	if len(raw) == 0 {
		return ""
	}
	return `<img alt="Output" src="data:` + t + `;base64,` + base64.StdEncoding.EncodeToString(raw) + `">`
}
