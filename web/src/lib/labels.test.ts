import { test } from "node:test";
import assert from "node:assert/strict";
import { contrast, labelText, scopeOf } from "./labels.ts";

test("labelText picks the text that contrasts more", () => {
  assert.equal(labelText("#d73a4a"), "#000000"); // 4.8:1, against white's 4.4:1
  assert.equal(labelText("#0075ca"), "#ffffff");
  assert.equal(labelText("#fbca04"), "#000000");
  assert.equal(labelText("#ffffff"), "#000000");
  assert.equal(labelText("#000000"), "#ffffff");
  assert.equal(labelText("junk"), "#ffffff");
});

test("labelText: the better of black and white is at least 4.5:1 for any colour", () => {
  for (let r = 0; r < 256; r += 17)
    for (let g = 0; g < 256; g += 17)
      for (let b = 0; b < 256; b += 17) {
        const c = "#" + [r, g, b].map((v) => v.toString(16).padStart(2, "0")).join("");
        assert.ok(contrast(c, labelText(c)) >= 4.5, c);
      }
});

test("scopeOf is the name up to the last /", () => {
  assert.equal(scopeOf("kind/bug"), "kind");
  assert.equal(scopeOf("a/b/c"), "a/b");
  assert.equal(scopeOf("bug"), "");
  assert.equal(scopeOf("/x"), "");
});
