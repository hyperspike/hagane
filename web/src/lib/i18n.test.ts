import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { format, pickLocale, pseudo, t } from "./i18n.ts";

test("messages are formatted as internal/i18n formats them", () => {
  assert.equal(format("Hello {who}.", { who: "bob" }), "Hello bob.");
  assert.equal(format("{count} request | {count} requests", { count: 1 }), "1 request");
  assert.equal(format("{count} request | {count} requests", { count: 3 }), "3 requests");
  assert.equal(format("none | one | {count} many", { count: 0 }), "none");
  assert.equal(format("{missing} stays"), "{missing} stays");
  assert.equal(t("app.approvals.waiting", { count: 2 }), "2 agent requests waiting for you");
});

test("the pseudo-locale is Go's", () => {
  // internal/i18n's TestPseudo checks the same message the same way.
  const p = pseudo("{count} agent request | {count} agent requests");
  assert.match(p, /^⟦\{count\} áĝéñţ ŕéǫúéšţ·+⟧ \| ⟦\{count\} /);
  assert.ok(!/agent/.test(p));
});

test("a locale is the stored one, else the browser's, else English", () => {
  assert.equal(pickLocale("en-XA", ["fr"]), "en-XA");
  assert.equal(pickLocale(null, ["fr-FR", "en-GB"]), "en");
  assert.equal(pickLocale("xx", []), "en");
});

// The app's shell is all through the catalogue: no text of its own in
// these templates. A component joins the list once it is converted.
const converted = [
  "App.vue",
  "components/AppHeader.vue",
  "components/AppFooter.vue",
  "components/UserMenu.vue",
  "components/Loading.vue",
  "components/LoadMore.vue",
  "components/ErrorState.vue",
];

test("converted templates have no text of their own", () => {
  for (const f of converted) {
    const src = readFileSync(new URL("../" + f, import.meta.url), "utf8");
    const tpl = src.slice(src.indexOf("<template>"), src.lastIndexOf("</template>"));
    const text = tpl.replace(/\{\{[\s\S]*?\}\}/g, "").match(/>([^<>]*[A-Za-z]{2,}[^<>]*)</g) ?? [];
    assert.deepEqual(text, [], `${f} has text outside the catalogue`);
    const attrs = tpl.match(/\s(?:aria-label|placeholder|title|alt)="[^"]*[A-Za-z]{2,}[^"]*"/g) ?? [];
    assert.deepEqual(attrs, [], `${f} has attribute text outside the catalogue`);
  }
});
