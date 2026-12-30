import { test } from "node:test";
import assert from "node:assert/strict";
import tokens from "../../tokens.json" with { type: "json" };
import { THEMES, split } from "./palette.ts";

test("split gives each theme's mode and brand", () => {
  assert.deepEqual(split("auto"), { mode: "auto" });
  assert.deepEqual(split("dark"), { mode: "dark" });
  assert.deepEqual(split("hyperspike"), { mode: "auto", brand: "hyperspike" });
  assert.deepEqual(split("hyperspike-light"), { mode: "light", brand: "hyperspike" });
  assert.deepEqual(split("hyperspike-dark"), { mode: "dark", brand: "hyperspike" });
  for (const th of THEMES) {
    const b = split(th).brand;
    if (b) assert.ok(b in tokens.brands, th);
  }
});

// sRGB channels 0..1 and alpha, from #rrggbb[aa] or oklch(L C H).
function parse(c: string): number[] {
  let m = c.match(/^#([0-9a-f]{6})([0-9a-f]{2})?$/i);
  if (m) {
    const n = parseInt(m[1]!, 16);
    return [(n >> 16) / 255, ((n >> 8) & 255) / 255, (n & 255) / 255, m[2] ? parseInt(m[2], 16) / 255 : 1];
  }
  m = c.match(/^oklch\(([\d.]+) ([\d.]+) ([\d.]+)\)$/);
  if (!m) throw new Error(`colour ${c}`);
  const [L, C, H] = [+m[1]!, +m[2]!, (+m[3]! * Math.PI) / 180];
  const [a, b] = [C * Math.cos(H), C * Math.sin(H)];
  const l = (L + 0.3963377774 * a + 0.2158037573 * b) ** 3;
  const mm = (L - 0.1055613458 * a - 0.0638541728 * b) ** 3;
  const s = (L - 0.0894841775 * a - 1.291485548 * b) ** 3;
  const g = (x: number) => ((x = Math.min(1, Math.max(0, x))) <= 0.0031308 ? 12.92 * x : 1.055 * x ** (1 / 2.4) - 0.055);
  return [4.0767416621 * l - 3.3077115913 * mm + 0.2309699292 * s, -1.2684380046 * l + 2.6097574011 * mm - 0.3413193965 * s, -0.0041960863 * l - 0.7034186147 * mm + 1.707614701 * s].map(g).concat(1);
}
const lum = (c: number[]) => [0.2126, 0.7152, 0.0722].reduce((t, k, i) => t + k * (c[i]! <= 0.04045 ? c[i]! / 12.92 : ((c[i]! + 0.055) / 1.055) ** 2.4), 0);
const over = (fg: number[], bg: number[]) => fg.slice(0, 3).map((v, i) => v * fg[3]! + bg[i]! * (1 - fg[3]!)).concat(1);
function ratio(fg: string, bg: string, page: string): number {
  let B = parse(bg);
  if (B[3]! < 1) B = over(B, parse(page));
  let F = parse(fg);
  if (F[3]! < 1) F = over(F, B);
  const [x, y] = [lum(F), lum(B)].sort((p, q) => q - p) as [number, number];
  return (x + 0.05) / (y + 0.05);
}

type Colours = Record<string, string>;
const modes = ["light", "dark"] as const;
const brands = tokens.brands as Record<string, Record<(typeof modes)[number], Colours>>;
const cvds = tokens.colorBlind as Record<string, Partial<Record<(typeof modes)[number], Colours>>>;
function combos(): [string, Colours][] {
  const out: [string, Colours][] = [];
  for (const mode of modes)
    for (const [b, bo] of [["plain", {}], ...Object.entries(brands).map(([k, v]) => [k, v[mode]])] as [string, Colours][])
      for (const [cv, co] of [["none", {}], ...Object.entries(cvds).map(([k, v]) => [k, v[mode] ?? {}])] as [string, Colours][])
        out.push([`${b} ${mode} ${cv}`, { ...(tokens.color[mode] as Colours), ...bo, ...co }]);
  return out;
}

test("every theme and colour vision meets WCAG AA", () => {
  const surfaces = ["surface.page", "surface.chrome", "surface.boxHeader", "surface.boxBody"];
  const code = ["surface.page", "surface.boxBody", "surface.inset", "diff.add.line", "diff.del.line"];
  const fails: string[] = [];
  for (const [name, c] of combos()) {
    const check = (fg: string, bg: string, min = 4.5) => {
      const r = ratio(c[fg]!, c[bg]!, c["surface.page"]!);
      if (r < min) fails.push(`${name}: ${fg} on ${bg} ${r.toFixed(2)}`);
    };
    for (const s of [...surfaces, "surface.inset", "surface.input"]) for (const t of ["text.default", "text.secondary", "text.muted"]) check(t, s);
    for (const s of surfaces) for (const t of ["text.link", "success.text", "danger.text", "attention.text", "diff.stat.add", "diff.stat.del"]) check(t, s);
    for (const s of code) for (const k of Object.keys(c).filter((k) => k.startsWith("syntax.") || k === "text.default")) check(k, s);
    check("text.onAccent", "accent.bg");
    for (const bg of ["state.open.bg", "state.closed.bg", "danger.bg"]) check("state.open.text", bg);
    check("button.default.text", "button.default.bg");
    check("counter.text", "counter.bg");
    check("diff.hunk.text", "diff.hunk.bg");
    check("accent.bg", "surface.page", 3);
  }
  assert.deepEqual(fails, []);
});

test("colour vision changes success and danger, not just the diffs", () => {
  for (const [cvd, by] of Object.entries(cvds))
    for (const mode of modes) for (const k of ["state.open.bg", "success.text", "diff.stat.add"]) assert.ok(by[mode]?.[k], `${cvd} ${mode} ${k}`);
});

test("brands leave the colours colour vision swaps alone", () => {
  const swapped = new Set(Object.values(cvds).flatMap((v) => modes.flatMap((m) => Object.keys(v[m] ?? {}))));
  for (const [b, by] of Object.entries(brands)) for (const mode of modes) for (const k of Object.keys(by[mode])) assert.ok(!swapped.has(k), `${b} ${mode} sets ${k}`);
});
