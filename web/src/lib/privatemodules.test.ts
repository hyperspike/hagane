import { test } from "node:test";
import assert from "node:assert/strict";
import { joinPatterns, splitPatterns } from "./privatemodules.ts";

test("splitPatterns drops empty entries and spaces", () => {
  assert.deepEqual(splitPatterns(" example.com/acme/* ,,@acme/*,"), ["example.com/acme/*", "@acme/*"]);
  assert.deepEqual(splitPatterns(""), []);
});

test("joinPatterns takes lines or commas, once each", () => {
  assert.equal(joinPatterns("example.com/acme/*\n\n  @acme/* \nacme-*, @acme/*\n"), "example.com/acme/*,@acme/*,acme-*");
  assert.equal(joinPatterns("  \n"), "");
});
