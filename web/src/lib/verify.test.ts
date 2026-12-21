import { test } from "node:test";
import assert from "node:assert/strict";
import { signedBy } from "./verify.ts";

test("who signed it", () => {
  assert.equal(signedBy({ verified: true, reason: "valid", signer: "hagane" }), "Signed by Hagane, which made it.");
  assert.equal(signedBy({ verified: true, reason: "valid", signer: "alice", kind: "ssh" }), "Signed by alice with an SSH key.");
  assert.equal(signedBy({ verified: true, reason: "valid", signer: "bob", kind: "gpg" }), "Signed by bob with an OpenPGP key.");
  assert.equal(signedBy({ verified: true, reason: "valid" }), "Signed.");
});
