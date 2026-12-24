import { test } from "node:test";
import assert from "node:assert/strict";
import { proofCommand, signatureKind } from "./keyproof.ts";

test("proofCommand", () => {
  assert.equal(proofCommand("ssh", "hagane-key-proof-abc"), "printf %s 'hagane-key-proof-abc' | ssh-keygen -Y sign -n hagane -f ~/.ssh/id_ed25519");
  assert.equal(proofCommand("gpg", "hagane-key-proof-abc", "0123456789ABCDEF"),
    "printf %s 'hagane-key-proof-abc' | gpg --armor --detach-sign --local-user 0123456789ABCDEF");
  assert.match(proofCommand("gpg", "t"), /--local-user <key id>$/);
  assert.equal(proofCommand("ssh", "a'b").startsWith("printf %s 'ab'"), true);
});

test("signatureKind", () => {
  assert.equal(signatureKind("\n-----BEGIN SSH SIGNATURE-----\nU1NI\n-----END SSH SIGNATURE-----"), "ssh");
  assert.equal(signatureKind("-----BEGIN PGP SIGNATURE-----"), "gpg");
  assert.equal(signatureKind("ssh-ed25519 AAAA"), "");
});
