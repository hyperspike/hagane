import assert from "node:assert/strict";
import { test } from "node:test";
import { branchName, changeOf, checkPath, indentOf, keepEndings, mayEdit } from "./edit.ts";

test("line endings stay the file's own", () => {
  assert.equal(keepEndings("a\r\nb\r\n", "a\nc\n"), "a\r\nc\r\n");
  assert.equal(keepEndings("a\nb\n", "a\nc\n"), "a\nc\n");
  assert.equal(keepEndings("", "a\n"), "a\n");
});

test("a change is an update, a move, both or nothing", () => {
  assert.equal(changeOf("a", "a", "x", "x"), undefined);
  assert.equal(changeOf("a", "a", "x", undefined), undefined);
  assert.deepEqual(changeOf("a", "a", "x", ""), { action: "update", path: "a", content: "", encoding: "utf-8" });
  assert.deepEqual(changeOf("a", "b", "x", "x"), { action: "move", from_path: "a", path: "b" });
  assert.deepEqual(changeOf("a", "b", "x", "y"), { action: "move", from_path: "a", path: "b", content: "y", encoding: "utf-8" });
});

test("paths", () => {
  assert.equal(checkPath("docs/a.md"), "");
  for (const p of ["", "/a", "a/", "a//b", "a/../b", ".git/config"]) assert.notEqual(checkPath(p), "", p);
});

test("indent and branch names", () => {
  assert.equal(indentOf("a\n\tb\n"), "\t");
  assert.equal(indentOf("a\n    b\n"), "    ");
  assert.equal(indentOf("a\n  b\n"), "  ");
  assert.equal(branchName("bob", "release/1.x", 2), "bob/1.x-patch-2");
});

test("editing needs a branch and the permission", () => {
  const repo = { archived: false, viewer_permissions: ["repo.branches.write"] } as unknown as Parameters<typeof mayEdit>[0];
  assert.equal(mayEdit(repo, "main"), true);
  assert.equal(mayEdit(repo, "a".repeat(40)), false);
  assert.equal(mayEdit({ ...repo!, archived: true }, "main"), false);
  assert.equal(mayEdit({ ...repo!, viewer_permissions: [] }, "main"), false);
});
