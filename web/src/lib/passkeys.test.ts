import { test } from "node:test";
import assert from "node:assert/strict";
import { describeOperation, fromB64url, requestOptions, toB64url } from "./passkeys.ts";

test("base64url round-trips without padding", () => {
  for (const n of [0, 1, 2, 3, 31, 32, 33]) {
    const b = new Uint8Array(n).map((_, i) => (i * 37 + 251) & 255);
    const s = toB64url(b);
    assert.doesNotMatch(s, /[+/=]/);
    assert.deepEqual(new Uint8Array(fromB64url(s)), b);
  }
});

test("requestOptions decodes the challenge and allowed credentials", () => {
  const o = requestOptions({ publicKey: { challenge: "AQID", rpId: "hagane.test", userVerification: "required", allowCredentials: [{ id: "BAU", type: "public-key" }] } });
  assert.deepEqual(new Uint8Array(o.challenge as ArrayBuffer), new Uint8Array([1, 2, 3]));
  assert.equal(o.rpId, "hagane.test");
  assert.deepEqual(new Uint8Array(o.allowCredentials![0]!.id as ArrayBuffer), new Uint8Array([4, 5]));
});

test("describeOperation reads an operationId", () => {
  assert.equal(describeOperation("setEnterpriseIPAllowlist"), "Set enterprise i p allowlist");
  assert.equal(describeOperation("deleteOrganization"), "Delete organization");
});
