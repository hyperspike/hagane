import { strict as assert } from "node:assert";
import { test } from "node:test";
import { daysLeft, needsAttention, seatsText, type Licence } from "./licence.ts";

const base: Licence = { state: "valid", read_only: false, reason: "", seats: 50, seats_used: 12, tampered: false };

test("needsAttention", () => {
  assert.equal(needsAttention(null), false);
  assert.equal(needsAttention(base), false);
  assert.equal(needsAttention({ ...base, state: "trial" }), true);
  assert.equal(needsAttention({ ...base, state: "grace" }), true);
  assert.equal(needsAttention({ ...base, tampered: true }), true);
  assert.equal(needsAttention({ ...base, state: "off", seats: 0 }), false);
  assert.equal(needsAttention({ ...base, state: "off", tampered: true }), false);
});

test("seatsText", () => {
  assert.equal(seatsText(base), "12 of 50 seats used");
  assert.equal(seatsText({ ...base, seats: 0, seats_used: 1 }), "1 person; no seat limit");
  assert.equal(seatsText({ ...base, seats: 0 }), "12 people; no seat limit");
});

test("daysLeft", () => {
  const now = Date.parse("2027-01-01T00:00:00Z");
  assert.equal(daysLeft("2027-01-11T00:00:00Z", now), 10);
  assert.equal(daysLeft("2027-01-10T12:00:00Z", now), 10);
  assert.equal(daysLeft("2026-12-01T00:00:00Z", now), 0);
  assert.equal(daysLeft(undefined, now), 0);
});
