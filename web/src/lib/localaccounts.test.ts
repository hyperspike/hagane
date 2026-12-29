import { test } from "node:test";
import assert from "node:assert/strict";
import { invitationToken, passkeyFailure, providerSlug } from "./localaccounts.ts";

test("invitationToken reads only an invitation's fragment", () => {
  const tok = "Zq3m0n_8x-A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6";
  assert.equal(invitationToken(`#invitation=${tok}`), tok);
  assert.equal(invitationToken(`invitation=${tok}`), tok);
  assert.equal(invitationToken("#invitation=short"), undefined);
  assert.equal(invitationToken(`#invitation=${tok}&x=1`), undefined);
  assert.equal(invitationToken(""), undefined);
});

test("providerSlug takes only a slug", () => {
  assert.equal(providerSlug("local"), "local");
  assert.equal(providerSlug("local-acme"), "local-acme");
  assert.equal(providerSlug("../x"), undefined);
  assert.equal(providerSlug(["local"]), undefined);
  assert.equal(providerSlug(undefined), undefined);
});

test("passkeyFailure says what happened", () => {
  const cancelled = new Error("x");
  cancelled.name = "NotAllowedError";
  assert.match(passkeyFailure(cancelled), /cancelled/);
  assert.equal(passkeyFailure(new Error("This invitation has expired.")), "This invitation has expired.");
  assert.match(passkeyFailure(undefined), /didn't work/);
});
