import { test } from "node:test";
import assert from "node:assert/strict";
import { parseSize, storageShare } from "./storage.ts";

test("parseSize reads sizes", () => {
  assert.equal(parseSize(""), 0);
  assert.equal(parseSize("0"), 0);
  assert.equal(parseSize("1048576"), 1048576);
  assert.equal(parseSize("50 GiB"), 50 * 1024 ** 3);
  assert.equal(parseSize("2t"), 2 * 1024 ** 4);
  assert.equal(parseSize("1.5 MB"), 1572864);
});

test("parseSize refuses what isn't one", () => {
  assert.equal(parseSize("lots"), null);
  assert.equal(parseSize("5 PB"), null);
  assert.equal(parseSize("-1"), null);
});

test("storageShare is a percentage, 0 with no limit", () => {
  assert.equal(storageShare(50, 200), 25);
  assert.equal(storageShare(50, 0), 0);
});
