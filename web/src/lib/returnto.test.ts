import { test } from "node:test";
import assert from "node:assert/strict";
import { safeReturnTo } from "./returnto.ts";

test("safeReturnTo keeps redirects on this site", () => {
  assert.equal(safeReturnTo("/acme/widgets?tab=x#L3"), "/acme/widgets?tab=x#L3");
  for (const bad of ["//evil.test/x", "/\\evil.test", "https://evil.test", "javascript:alert(1)", "/a\r\nSet-Cookie: x", "", undefined, ["/a"]]) {
    assert.equal(safeReturnTo(bad), "/", String(bad));
  }
});
