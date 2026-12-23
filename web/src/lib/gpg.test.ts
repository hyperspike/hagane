import { test } from "node:test";
import assert from "node:assert/strict";
import type { SigningKey } from "../api/types.ts";
import { groupFingerprint, keyEmails, keyKind, stateHelp } from "./gpg.ts";

const key = (over: Partial<SigningKey>): SigningKey => ({
  id: "k",
  kind: "gpg",
  title: "",
  fingerprint: "0123456789ABCDEF0123456789ABCDEF01234567",
  emails: [],
  state: "valid",
  created_at: "2026-12-23T00:00:00Z",
  ...over,
});

test("groupFingerprint", () => {
  assert.equal(groupFingerprint("0123456789ABCDEF0123456789ABCDEF01234567"), "0123 4567 89AB CDEF 0123 4567 89AB CDEF 0123 4567");
  assert.equal(groupFingerprint("ABC"), "ABC");
});

test("keyKind", () => {
  assert.equal(keyKind("  -----BEGIN PGP PUBLIC KEY BLOCK-----\n..."), "gpg");
  assert.equal(keyKind("-----BEGIN PGP PRIVATE KEY BLOCK-----"), "gpg-private");
  assert.equal(keyKind("-----BEGIN OPENSSH PRIVATE KEY-----"), "ssh-private");
  assert.equal(keyKind("ssh-ed25519 AAAA me"), "ssh");
  assert.equal(keyKind("hello"), "");
});

test("keyEmails", () => {
  const k = key({ emails: ["Alice@Acme.test", "alice@home.test"] });
  assert.deepEqual(keyEmails(k, ["alice@acme.test"]), [
    { email: "Alice@Acme.test", yours: true },
    { email: "alice@home.test", yours: false },
  ]);
});

test("stateHelp", () => {
  assert.equal(stateHelp(key({})), "");
  assert.match(stateHelp(key({ state: "expired" })), /quick-set-expire 0123456789ABCDEF0123456789ABCDEF01234567/);
  assert.match(stateHelp(key({ state: "revoked" })), /revoked/);
  assert.match(stateHelp(key({ state: "cannot_sign" })), /quick-add-key/);
});
