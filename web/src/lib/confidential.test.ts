import { test } from "node:test";
import assert from "node:assert/strict";
import { publishing } from "./confidential.ts";

test("publishing says how many comments show", () => {
  assert.match(publishing(0), /see its description and its history/);
  assert.match(publishing(1), /its description, its comment and/);
  assert.match(publishing(12), /all 12 comments and its history, earlier titles included/);
});
