import { test } from "node:test";
import assert from "node:assert/strict";
import { leaseState } from "./scaleSets.ts";

test("leaseState", () => {
  assert.equal(leaseState({ live: true, lease_frozen: false }), "live");
  assert.equal(leaseState({ live: true, lease_frozen: true }), "held");
  assert.equal(leaseState({ live: false, lease_frozen: true }), "expired");
  assert.equal(leaseState({ live: false, lease_frozen: false }), "expired");
});
