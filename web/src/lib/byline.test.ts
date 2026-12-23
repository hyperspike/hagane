import assert from "node:assert/strict";
import { test } from "node:test";
import { foreign, from, nameOf, same } from "./byline.ts";

const here = { login: "alice" };
const there = { login: "ghost", imported: { login: "alice", host: "https://github.com" } };
const mapped = { login: "alice", imported: { login: "al", host: "https://github.com" } };
const gone = { login: "ghost" };

test("an imported account is named, and is no one here", () => {
  assert.equal(nameOf(there), "alice");
  assert.equal(from(there), "github.com");
  assert.equal(foreign(there), true);
  assert.equal(foreign(mapped), false);
  assert.equal(nameOf(mapped), "alice");
  assert.equal(nameOf(undefined), "ghost");
  assert.equal(from(here), "");
});

test("a login shared with someone here is not the same person", () => {
  assert.equal(same(here, there), false);
  assert.equal(same(there, there), true);
  assert.equal(same(here, mapped), true);
  assert.equal(same(gone, gone), false);
  assert.equal(same(there, { login: "ghost", imported: { login: "alice", host: "https://git.acme.test" } }), false);
});
