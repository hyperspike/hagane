// Recon of Forgejo 17.0.4's rendered UI: screenshots plus measurements of
// computed styles on rendered elements. It never fetches or reads stylesheets
// or templates: it observes what the browser draws, by role.
import { createRequire } from "module";
import fs from "fs";
const require = createRequire(import.meta.url);
// PLAYWRIGHT_CORE: a path to playwright-core, if it isn't resolvable from here.
const { chromium } = require(process.env.PLAYWRIGHT_CORE || "playwright-core");

const BASE = process.env.FORGEJO_URL || "http://localhost:3300";
const OUT = (process.env.RECON_OUT || new URL("./out", import.meta.url).pathname) + "/";
fs.mkdirSync(OUT + "shots", { recursive: true });

const R = "/acme/hagane";
const PAGES = [
  ["login", "/user/login", { anon: true }],
  ["404", "/acme/nope"],
  ["dashboard", "/"],
  ["explore-repos", "/explore/repos"],
  ["user-profile", "/alice"],
  ["org-home", "/acme"],
  ["org-teams", "/org/acme/teams"],
  ["org-team", "/org/acme/teams/backend"],
  ["org-settings", "/org/acme/settings"],
  ["repo-home", R],
  ["repo-home-readme-small", "/acme/widgets"],
  ["repo-empty", "/alice/empty"],
  ["tree", R + "/src/branch/main/internal/server"],
  ["blob-go", R + "/src/branch/main/internal/server/code.go"],
  ["blob-md", R + "/src/branch/main/docs/research/ui-security.md"],
  ["blob-yaml", R + "/src/branch/main/spec/permissions.yaml"],
  ["blame", R + "/blame/branch/main/internal/server/authz.go"],
  ["commits", R + "/commits/branch/main"],
  ["commit", R + "/commit/ab8e8ada01843ca30d1bfb2b284633481ceeb114"],
  ["branches", R + "/branches"],
  ["tags", R + "/tags"],
  ["releases", R + "/releases"],
  ["compare", R + "/compare/main...recon-ui"],
  ["issues", R + "/issues"],
  ["issue", R + "/issues/1"],
  ["labels", R + "/labels"],
  ["milestones", R + "/milestones"],
  ["pulls", R + "/pulls"],
  ["pull", R + "/pulls/3"],
  ["pull-files", R + "/pulls/3/files"],
  ["repo-settings", R + "/settings"],
  ["repo-collaborators", R + "/settings/collaboration"],
  ["repo-branch-protection", R + "/settings/branches"],
  ["user-settings", "/user/settings"],
  ["user-settings-apps", "/user/settings/applications"],
  ["admin", "/admin"],
];
const THEMES = ["forgejo-light", "forgejo-dark"];
const CB_THEMES = ["forgejo-light-deuteranopia-protanopia", "forgejo-dark-deuteranopia-protanopia",
  "forgejo-light-tritanopia", "forgejo-dark-tritanopia"];
const CB_PAGES = ["repo-home", "compare", "pull-files", "labels", "pulls", "commits"];
const NARROW = ["repo-home", "blob-go", "issue", "pull-files", "dashboard"];

// Runs in the page: measure every visible element by role and computed style.
function measure() {
  const cx = document.createElement("canvas").getContext("2d", { willReadFrequently: true });
  const rgba = (s) => {
    if (!s || s === "transparent") return null;
    if (s.startsWith("rgb")) return s.match(/[\d.]+/g).map(Number);
    cx.clearRect(0, 0, 1, 1); cx.fillStyle = s; cx.fillRect(0, 0, 1, 1);
    const d = cx.getImageData(0, 0, 1, 1).data; return [d[0], d[1], d[2], d[3] / 255];
  };
  const lum = ([r, g, b]) => { const f = (c) => { c /= 255; return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4; }; return 0.2126 * f(r) + 0.7152 * f(g) + 0.0722 * f(b); };
  const contrast = (a, b) => { const [x, y] = [lum(a), lum(b)].sort((p, q) => q - p); return (x + 0.05) / (y + 0.05); };
  const bgOf = (el) => {
    for (let e = el; e; e = e.parentElement) {
      const c = rgba(getComputedStyle(e).backgroundColor);
      if (c && (c.length < 4 || c[3] > 0.5)) return c.slice(0, 3);
    }
    return [255, 255, 255];
  };
  const tally = {}; const bump = (k, v) => { if (!v) return; (tally[k] ??= {}); tally[k][v] = (tally[k][v] || 0) + 1; };
  const lowContrast = [];
  const all = [...document.body.querySelectorAll("*")];
  for (const el of all) {
    const r = el.getBoundingClientRect();
    if (r.width === 0 || r.height === 0) continue;
    const s = getComputedStyle(el);
    if (s.visibility === "hidden" || s.display === "none") continue;
    const ownText = [...el.childNodes].some((n) => n.nodeType === 3 && n.textContent.trim());
    if (ownText) {
      bump("text.color", s.color); bump("font.size", s.fontSize); bump("font.weight", s.fontWeight);
      bump("font.lineHeight", s.fontSize + "/" + s.lineHeight); bump("font.family", s.fontFamily.split(",")[0]);
      const fg = rgba(s.color), bg = bgOf(el);
      if (fg && (fg.length < 4 || fg[3] > 0)) {
        const cr = contrast(fg.slice(0, 3), bg); const large = parseFloat(s.fontSize) >= 24 || (parseFloat(s.fontSize) >= 18.66 && +s.fontWeight >= 700);
        if (cr < (large ? 3 : 4.5)) lowContrast.push({ text: el.textContent.trim().slice(0, 40), tag: el.tagName.toLowerCase(), fg: s.color, bg: `rgb(${bg.join(", ")})`, ratio: +cr.toFixed(2) });
      }
    }
    const bgc = rgba(s.backgroundColor); if (bgc && (bgc.length < 4 || bgc[3] > 0)) bump("bg.color", s.backgroundColor);
    if (parseFloat(s.borderTopWidth) > 0) { bump("border.color", s.borderTopColor); bump("border.width", s.borderTopWidth); }
    if (s.borderRadius !== "0px") bump("radius", s.borderRadius);
    if (s.boxShadow !== "none") bump("shadow", s.boxShadow);
    if (s.padding !== "0px") bump("padding", s.padding);
    if (s.gap && s.gap !== "normal") bump("gap", s.gap);
  }
  // Landmarks: measured boxes for the parts a layout is built from.
  const box = (el) => { if (!el) return null; const r = el.getBoundingClientRect(); const s = getComputedStyle(el);
    return { x: Math.round(r.x), y: Math.round(r.y), w: Math.round(r.width), h: Math.round(r.height), color: s.color, bg: s.backgroundColor,
      font: `${s.fontWeight} ${s.fontSize}/${s.lineHeight}`, padding: s.padding, radius: s.borderRadius, border: `${s.borderTopWidth} ${s.borderTopStyle} ${s.borderTopColor}`, shadow: s.boxShadow }; };
  const q = (sel) => document.querySelector(sel);
  const landmarks = {
    header: box(q("body > div nav, #navbar, nav")),
    main: box(q("main, [role=main], .page-content")),
    container: box(q(".page-content > .ui.container, main .ui.container, .ui.container")),
    footer: box(q("footer")),
    h1: box(q("h1")), h2: box(q("h2")), h3: box(q("h3")), h4: box(q("h4")),
    link: box(q("main a[href]:not(.ui)")),
    buttonPrimary: box(q(".ui.primary.button, button.primary")),
    buttonBasic: box(q(".ui.basic.button, .ui.button:not(.primary)")),
    input: box(q("input[type=text], input[type=search], input:not([type])")),
    dropdown: box(q(".ui.dropdown")),
    label: box(q(".ui.label")),
    tabs: box(q(".ui.tabular.menu, .secondary.menu, .overflow-menu-items")),
    tabActive: box(q(".ui.tabular.menu .active.item, .overflow-menu-items .active.item")),
    segment: box(q(".ui.segment")),
    table: box(q("table")), tableRow: box(q("table tr:nth-child(2), #repo-files-table > *:nth-child(2)")),
    code: box(q("code, .code-inner, pre")),
    lineNum: box(q(".lines-num")),
    diffAdd: box(q(".added-code, .lines-code.code-diff-added, .code-diff-added")),
    diffDel: box(q(".removed-code, .lines-code.code-diff-removed, .code-diff-removed")),
    avatar: box(q("img.avatar, .avatar")),
    flash: box(q(".flash-message, .ui.message")),
    stateOpen: box(q(".ui.green.label, .issue-state-label, .label.green")),
  };
  return { url: location.pathname, title: document.title, theme: document.documentElement.dataset.theme, tally, lowContrast: lowContrast.slice(0, 60), lowContrastCount: lowContrast.length, landmarks };
}

const b = await chromium.launch();
const ctx = await b.newContext({ viewport: { width: 1280, height: 900 }, deviceScaleFactor: 1 });
const anon = await b.newContext({ viewport: { width: 1280, height: 900 } });
const p = await ctx.newPage();
await p.goto(BASE + "/user/login");
await p.fill("#user_name", "alice"); await p.fill("#password", "recon-pass-1234");
await Promise.all([p.waitForNavigation(), p.click("form button.primary")]);

async function setTheme(theme) {
  await p.goto(BASE + "/user/settings/appearance");
  await p.evaluate(async (theme) => {
    await fetch("/user/settings/appearance/theme", { method: "POST", body: new URLSearchParams({ theme }) });
  }, theme);
  await p.goto(BASE + "/");
  const got = await p.evaluate(() => document.documentElement.dataset.theme);
  if (got !== theme) throw new Error(`theme ${theme} not applied (got ${got})`);
}

const results = [];
async function shoot(page, name, path, theme, tag) {
  await page.goto(BASE + path, { waitUntil: "load" });
  await page.waitForTimeout(600);
  const file = `${name}.${tag}.png`;
  await page.screenshot({ path: OUT + "shots/" + file, fullPage: true });
  const m = await page.evaluate(measure);
  results.push({ name, path, theme, tag, file, ...m });
  console.log(tag, name, m.theme, "lowContrast:", m.lowContrastCount);
}

for (const theme of [...THEMES, ...CB_THEMES]) {
  await setTheme(theme);
  const pages = THEMES.includes(theme) ? PAGES : PAGES.filter(([n]) => CB_PAGES.includes(n));
  for (const [name, path, opt] of pages) await shoot(opt?.anon ? await anon.newPage() : p, name, path, theme, theme);
}
await setTheme("forgejo-light");
for (const [w, tag] of [[768, "w768"], [390, "w390"]]) {
  await p.setViewportSize({ width: w, height: 900 });
  for (const [name, path] of PAGES.filter(([n]) => NARROW.includes(n))) await shoot(p, name, path, "forgejo-light", tag);
}
await setTheme("forgejo-auto");
fs.writeFileSync(OUT + "measurements.json", JSON.stringify(results, null, 1));
await b.close();
