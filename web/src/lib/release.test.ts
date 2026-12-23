import assert from "node:assert/strict";
import { test } from "node:test";
import { assetURL, checkTag, MAX_ASSET, pick } from "./release.ts";

test("a file's address escapes its tag and name", () => {
  assert.equal(assetURL({ owner: "acme", repo: "w" }, "v1/x", "a b.zip"), "/api/ui/repos/acme/w/tags/v1%2Fx/release/assets/a%20b.zip");
});

test("tags git takes", () => {
  for (const ok of ["v1", "v1.2.3-rc.1", "release/2026", "a@b"]) assert.equal(checkTag(ok), "", ok);
  for (const bad of ["", "a b", "-x", "a..b", "x.lock", "x.", "/x", "x/", "a//b", ".x", "a/.b", "a~1", "@", "a@{b", "x".repeat(256)]) assert.notEqual(checkTag(bad), "", bad);
});

test("picking files", () => {
  const f = (name: string, size = 1) => ({ name, size });
  assert.deepEqual(pick([], [f("a", 1)], [f("a", 2), f("b")]), { files: [f("a", 2), f("b")], refused: "" });
  const r = pick(["a"], [], [f("a"), f("b")]);
  assert.deepEqual(r.files, [f("b")]);
  assert.match(r.refused, /^The release has a already/);
  assert.match(pick([], [], [f("big", MAX_ASSET + 1)]).refused, /over 2 GiB/);
});
