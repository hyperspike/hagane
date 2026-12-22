package sfc

import (
	"testing"
)

func TestParse(t *testing.T) {
	src := []byte(`<!-- <script>no</script> -->
<template/>
<TEMPLATE lang="pug">p hi</TEMPLATE>
<template>
  <a title="x">y</a>
  <template v-if="a"><b /></template>
  <template v-slot:x />
</template>
<script lang="ts">const a = "</scripts>"; </script >
<script setup lang="TS">
const b = 1
</SCRIPT>
<i18n>{"en": {}}</i18n>
<style scoped>a{}</style>`)
	blocks := Parse(src)
	var tags []string
	for _, b := range blocks {
		tags = append(tags, b.Tag)
	}
	if got := len(blocks); got != 7 {
		t.Fatalf("%d blocks %v, want 7", got, tags)
	}
	self := blocks[0]
	if self.Tag != "template" || self.Start != self.End || src[self.Close-2] != '/' {
		t.Errorf("self-closing template %+v", self)
	}
	if b := blocks[1]; b.Lang() != "pug" || string(src[b.Start:b.End]) != "p hi" {
		t.Errorf("pug template %+v", b)
	}
	tmpl := blocks[2]
	if body := string(src[tmpl.Start:tmpl.End]); body != "\n  <a title=\"x\">y</a>\n  <template v-if=\"a\"><b /></template>\n  <template v-slot:x />\n" {
		t.Errorf("template body %q", body)
	}
	if string(src[tmpl.Open:tmpl.Start]) != "<template>" || string(src[tmpl.End:tmpl.Close]) != "</template>" {
		t.Errorf("template tags %q %q", src[tmpl.Open:tmpl.Start], src[tmpl.End:tmpl.Close])
	}
	if b := blocks[3]; string(src[b.Start:b.End]) != `const a = "</scripts>"; ` || b.Has("setup") {
		t.Errorf("script %q", src[b.Start:b.End])
	}
	if b := blocks[4]; string(src[b.Start:b.End]) != "\nconst b = 1\n" || !b.Has("setup") || b.Lang() != "ts" {
		t.Errorf("script setup %q lang %q", src[b.Start:b.End], b.Lang())
	}
	if b := blocks[5]; b.Tag != "i18n" {
		t.Errorf("custom block %+v", b)
	}
	if b := blocks[6]; b.Tag != "style" || !b.Has("scoped") || string(src[b.Start:b.End]) != "a{}" {
		t.Errorf("style %+v", b)
	}

	out := Blank(src, [][2]int{{tmpl.Open, tmpl.Close}})
	if len(out) != len(src) || string(out[tmpl.Open:tmpl.Close]) != string(src[tmpl.Open:tmpl.Close]) {
		t.Fatal("Blank did not keep the range")
	}
	for i := range src {
		if (src[i] == '\n') != (out[i] == '\n') {
			t.Fatalf("Blank moved a newline at %d", i)
		}
		if (i < tmpl.Open || i >= tmpl.Close) && out[i] != '\n' && out[i] != ' ' {
			t.Fatalf("Blank kept %q at %d", out[i], i)
		}
	}
}

func TestParseUnclosed(t *testing.T) {
	b := Parse([]byte("<template><div>\n<script>let x"))
	if len(b) != 1 || b[0].Tag != "template" || b[0].End != len("<template><div>\n<script>let x") {
		t.Errorf("unclosed template: %+v", b)
	}
	b = Parse([]byte("<script>let x"))
	if len(b) != 1 || b[0].Tag != "script" {
		t.Errorf("unclosed script: %+v", b)
	}
	for _, s := range []string{"", "<", "<<>", "</template>", "<script", `<script lang="ts`, "<!--", "<template><!--"} {
		Parse([]byte(s)) // must not panic
	}
}

func TestBlankComments(t *testing.T) {
	got := string(BlankComments([]byte("a<!-- b\nc -->d<!-- e")))
	if got != "a      \n     d      " {
		t.Errorf("%q", got)
	}
}
