package sfc

import (
	"testing"
)

func TestScanMarkupAstro(t *testing.T) {
	src := []byte(`---
const xs = [1, 2];
---
<Layout title={t} x-data="{ open: false }">
  {xs.map((x) => x < 2 && <li class="a" data-n={x}>{x}</li>)}
  <p>It's {"}"} here</p>
  <script>let s = "<b>";</script>
  <style is:global>.a { color: red }</style>
</Layout>`)
	fm, ok := Frontmatter(src)
	if !ok || string(src[fm.Start:fm.End]) != "const xs = [1, 2];\n" {
		t.Fatalf("frontmatter %v %q", ok, src[fm.Start:fm.End])
	}
	m := ScanMarkup(src, fm.Close, Astro)
	var exprs []string
	for _, e := range m.Exprs {
		exprs = append(exprs, string(src[e.Open:e.Close+1]))
	}
	want := []string{"{t}", "{xs.map((x) => x < 2 && <li class=\"a\" data-n={x}>{x}</li>)}", "{x}", "{x}", `{"}"}`}
	if len(exprs) != len(want) {
		t.Fatalf("exprs %q, want %q", exprs, want)
	}
	for i := range want {
		if exprs[i] != want[i] {
			t.Errorf("expr %d %q, want %q", i, exprs[i], want[i])
		}
	}
	if e := m.Exprs[0]; e.Attr != "title" || !e.InTag || e.Depth != 0 {
		t.Errorf("title expr %+v", e)
	}
	if e := m.Exprs[2]; e.Attr != "data-n" || e.Depth != 1 {
		t.Errorf("nested attribute expr %+v", e)
	}
	nested := 0
	for _, tg := range m.Tags {
		if tg.Depth == 1 {
			nested++
		}
	}
	if nested != 2 { // <li> and </li>
		t.Errorf("%d tags inside expressions, want 2", nested)
	}
	if len(m.Blocks) != 2 || m.Blocks[0].Tag != "script" || m.Blocks[1].Tag != "style" || !m.Blocks[1].Has("is:global") {
		t.Errorf("blocks %+v", m.Blocks)
	}
}

func TestScanMarkupSvelte(t *testing.T) {
	src := []byte(`<script lang="ts">let a = '{';</script>
<div class="x {on ? 'y' : ''}" {...rest} on:click={() => go({ a })}>{#if a}{/if}</div>`)
	m := ScanMarkup(src, 0, Svelte)
	if len(m.Blocks) != 1 || m.Blocks[0].Lang() != "ts" || !m.Blocks[0].IsScript() {
		t.Fatalf("blocks %+v", m.Blocks)
	}
	var got []string
	for _, e := range m.Exprs {
		got = append(got, e.Attr+"="+string(src[e.Open+1:e.Close]))
	}
	want := []string{"class=on ? 'y' : ''", "=...rest", "on:click=() => go({ a })", "=#if a", "=/if"}
	if len(got) != len(want) {
		t.Fatalf("exprs %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("expr %d %q, want %q", i, got[i], want[i])
		}
	}
	if !m.Exprs[0].Quoted {
		t.Errorf("class expression not quoted")
	}
}

func TestLines(t *testing.T) {
	x := Lines([]byte("a\nbc\n\nd"))
	for off, want := range map[int]int{0: 1, 1: 1, 2: 2, 4: 2, 5: 3, 6: 4} {
		if got := x.Line(off); got != want {
			t.Errorf("Line(%d) = %d, want %d", off, got, want)
		}
	}
}
