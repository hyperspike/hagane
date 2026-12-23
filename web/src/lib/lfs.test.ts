import { test } from "node:test";
import assert from "node:assert/strict";
import { lfsURL, parsePointer } from "./lfs.ts";

const oid = "4d7a214614ab2935c943f9e0ff69d22eadbb8f32b1258daaa5e2ca24d17e2393";

test("a pointer's file", () => {
  assert.deepEqual(parsePointer(`version https://git-lfs.github.com/spec/v1\noid sha256:${oid}\nsize 12345\n`), { oid, size: 12345 });
  assert.deepEqual(parsePointer(`version https://git-lfs.github.com/spec/v1\r\noid sha256:${oid}\r\nsize 0\r\n`), { oid, size: 0 });
  assert.equal(parsePointer(`oid sha256:${oid}\nsize 1\n`), null);
  assert.equal(parsePointer("version https://git-lfs.github.com/spec/v1\noid sha256:abc\nsize 1\n"), null);
  assert.equal(parsePointer(""), null);
});

test("its download", () => {
  assert.equal(lfsURL({ owner: "acme", repo: "site" }, oid, "art/big logo.psd"), `/api/ui/repos/acme/site/lfs/${oid}/content?name=big+logo.psd`);
});
