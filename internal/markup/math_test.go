package markup_test

import (
	"strings"
	"testing"
)

func TestMath(t *testing.T) {
	for _, c := range []struct {
		name, src string
		want, not []string
	}{
		{"inline", "Euler: $e^{i\\pi}+1=0$.", []string{`<math`, `display="inline"`, `<mi>π</mi>`, "Euler: "}, nil},
		{"inline with backticks", "Area $`\\pi r^2`$ here", []string{`<math`, `<msup>`}, nil},
		{"money isn't maths", "costs $5 and $10 today", []string{"costs $5 and $10 today"}, []string{"<math"}},
		{"a space after the opening $", "a $ b$ c", []string{"a $ b$ c"}, []string{"<math"}},
		{"escaped", `price \$x$ ok`, nil, []string{"<math"}},
		{"display block", "Before\n\n$$\n\\frac{a}{b}\n$$\n\nAfter", []string{`display="block"`, `<mfrac>`, "<p>After</p>"}, nil},
		{"one-line block", "$$ x^2 $$", []string{`display="block"`}, nil},
		{"math fence", "```math\n\\sqrt{2}\n```", []string{`<msqrt>`, `display="block"`}, []string{"<pre>"}},
		{"in code, not maths", "`$x$`", []string{"<code>$x$</code>"}, []string{"<math"}},
		{"macros refused, as source", `$\def\a{xx}\a$`, []string{`<code class="language-math">\def\a{xx}\a</code>`}, []string{"<math"}},
		{"unknown command, as source", `$\href{javascript:alert(1)}{x}$`, []string{`<code class="language-math">`}, []string{"<math", "<a "}},
		{"no style survives", "$x$", nil, []string{"style="}},
		{"the TeX kept for copying", "$a<b$", []string{`<annotation encoding="application/x-tex">a&lt;b</annotation>`}, nil},
	} {
		got := render(t, c.src)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %s doesn't have %s", c.name, got, w)
			}
		}
		for _, n := range c.not {
			if strings.Contains(got, n) {
				t.Errorf("%s: %s has %s", c.name, got, n)
			}
		}
	}
}

func TestMathLimits(t *testing.T) {
	long := "$" + strings.Repeat("x+", 1001) + "$"
	if got := render(t, long); strings.Contains(got, "<math") {
		t.Error("a formula over 2000 bytes rendered")
	}
	many := strings.Repeat("$x$ ", 205)
	if n := strings.Count(render(t, many), "<math"); n != 200 {
		t.Errorf("%d formulas rendered, want 200", n)
	}
}
