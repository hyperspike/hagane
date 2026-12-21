import { createRequire } from "module";
import fs from "fs";
const require = createRequire(import.meta.url);
// PLAYWRIGHT_CORE: a path to playwright-core, if it isn't resolvable from here.
const { chromium } = require(process.env.PLAYWRIGHT_CORE || "playwright-core");
const B = process.env.FORGEJO_URL || "http://localhost:3300";
const b = await chromium.launch(); const p = await b.newPage({ viewport: { width: 1280, height: 900 } });
await p.goto(B + "/user/login");
await p.fill("#user_name", "alice"); await p.fill("#password", "recon-pass-1234");
await Promise.all([p.waitForNavigation(), p.click("form button.primary")]);
// role -> [page, selector, properties]
const ROLES = {
  "page.bg": ["/acme/hagane", "body", ["backgroundColor", "color"]],
  "header.bg": ["/acme/hagane", "#navbar", ["backgroundColor", "color", "borderBottomColor"]],
  "link": ["/acme/hagane/issues/1", ".timeline a.author ~ a, .issue-title-meta a", ["color"]],
  "text.muted": ["/acme/hagane/issues/1", ".issue-title-meta, .text.grey, .muted", ["color"]],
  "box.header": ["/acme/hagane/src/branch/main/internal/server/code.go", "h4.file-header, .file-header", ["backgroundColor", "color", "borderTopColor"]],
  "box.body": ["/acme/hagane/src/branch/main/internal/server/code.go", ".file-view, .non-diff-file-content", ["backgroundColor", "borderTopColor"]],
  "code.lineNum": ["/acme/hagane/src/branch/main/internal/server/code.go", ".lines-num", ["color", "backgroundColor"]],
  "code.text": ["/acme/hagane/src/branch/main/internal/server/code.go", ".lines-code", ["color", "backgroundColor", "fontFamily", "fontSize", "lineHeight"]],
  "inlineCode": ["/acme/hagane/issues/1", ".markup code", ["color", "backgroundColor", "fontSize", "borderRadius", "padding"]],
  "button.primary": ["/acme/hagane/issues/1", ".ui.primary.button", ["color", "backgroundColor", "borderTopColor"]],
  "button.default": ["/acme/hagane/issues/1", ".ui.basic.button, .ui.button:not(.primary):not(.basic)", ["color", "backgroundColor", "borderTopColor"]],
  "state.open": ["/acme/hagane/issues/1", ".issue-state-label, .ui.green.label", ["color", "backgroundColor"]],
  "state.merged": ["/acme/hagane/pulls/3", ".issue-state-label, .ui.label", ["color", "backgroundColor"]],
  "diff.addLine": ["/acme/hagane/pulls/3/files", "td.lines-code.code-diff-added", ["backgroundColor", "color"]],
  "diff.addWord": ["/acme/hagane/pulls/3/files", ".added-code", ["backgroundColor"]],
  "diff.delLine": ["/acme/hagane/pulls/3/files", "td.lines-code.code-diff-removed", ["backgroundColor", "color"]],
  "diff.delWord": ["/acme/hagane/pulls/3/files", ".removed-code", ["backgroundColor"]],
  "diff.addNum": ["/acme/hagane/pulls/3/files", "td.lines-num.code-diff-added, .lines-num-new.code-diff-added", ["backgroundColor", "color"]],
  "diff.hunk": ["/acme/hagane/pulls/3/files", ".tag-code td, td.lines-code.code-inner.tag-code", ["backgroundColor", "color"]],
  "diff.statAdd": ["/acme/hagane/pulls/3/files", ".diff-stats-bar .diff-stats-add-bar, .text.green", ["color", "backgroundColor"]],
  "diff.statDel": ["/acme/hagane/pulls/3/files", ".text.red", ["color"]],
  "input": ["/acme/hagane/issues/1", "textarea", ["backgroundColor", "color", "borderTopColor", "borderRadius"]],
  "tab.active": ["/acme/hagane", ".overflow-menu-items .active.item, .ui.tabular .active.item", ["color", "borderBottomColor", "borderBottomWidth", "fontWeight"]],
  "label.counter": ["/acme/hagane", ".overflow-menu-items .ui.label, .ui.small.label", ["color", "backgroundColor", "fontSize", "borderRadius"]],
  "footer": ["/acme/hagane", "footer", ["backgroundColor", "color", "borderTopColor"]],
  "dropdown.menu": ["/acme/hagane/issues/1", ".ui.dropdown .menu", ["backgroundColor", "borderTopColor", "boxShadow", "borderRadius"]],
  "heatmap.levels": ["/", ".vch__legend rect, .heatmap-color, svg rect[class*=vch]", ["fill"]],
};
const THEMES = ["forgejo-light", "forgejo-dark", "forgejo-light-deuteranopia-protanopia", "forgejo-dark-deuteranopia-protanopia", "forgejo-light-tritanopia", "forgejo-dark-tritanopia"];
const out = {};
for (const th of THEMES) {
  await p.goto(B + "/user/settings/appearance");
  await p.evaluate(async (theme) => { await fetch("/user/settings/appearance/theme", { method: "POST", body: new URLSearchParams({ theme }) }); }, th);
  out[th] = {}; let cur = "";
  for (const [role, [path, sel, props]] of Object.entries(ROLES)) {
    if (path !== cur) { await p.goto(B + path, { waitUntil: "load" }); await p.waitForTimeout(400); cur = path; }
    out[th][role] = await p.evaluate(([sel, props]) => {
      const els = [...document.querySelectorAll(sel)].filter((e) => e.getClientRects().length);
      if (!els.length) return null;
      const vals = els.slice(0, 6).map((e) => { const c = getComputedStyle(e); return Object.fromEntries(props.map((k) => [k, c[k]])); });
      return [...new Set(vals.map((v) => JSON.stringify(v)))].map((s) => JSON.parse(s));
    }, [sel, props]);
  }
}
await p.goto(B + "/user/settings/appearance");
await p.evaluate(async () => { await fetch("/user/settings/appearance/theme", { method: "POST", body: new URLSearchParams({ theme: "forgejo-auto" }) }); });
fs.writeFileSync((process.env.RECON_OUT || new URL("./out", import.meta.url).pathname) + "/roles.json", JSON.stringify(out, null, 1));
await b.close();
