import assert from "node:assert/strict";
import { test } from "node:test";
import { complete, trigger } from "./complete.ts";

const at = (s: string) => trigger(s, s.length);

test("trigger: at the start of a word, outside code", () => {
  assert.deepEqual(at("cc @bo"), { kind: "@", term: "bo", start: 3 });
  assert.deepEqual(at("@acme/en"), { kind: "@", term: "acme/en", start: 0 });
  assert.deepEqual(at("a\nFixes #1"), { kind: "#", term: "1", start: 8 });
  assert.deepEqual(at("(#"), { kind: "#", term: "", start: 1 });
  for (const s of ["mail@bo", "a#1", "@bob ", "`@bo", "```\n@bo", "plain"]) assert.equal(at(s), undefined, s);
  assert.equal(at("`x` @bo")?.term, "bo");
  assert.equal(at("```\nx\n```\n@bo")?.term, "bo");
});

test("complete: one space after it, and the caret past that", () => {
  assert.deepEqual(complete("cc @bo", 6, { kind: "@", term: "bo", start: 3 }, "bob"), { text: "cc @bob ", caret: 8 });
  assert.deepEqual(complete("#1 now", 2, { kind: "#", term: "1", start: 0 }, "12"), { text: "#12 now", caret: 4 });
});
