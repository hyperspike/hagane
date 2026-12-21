import { test } from "node:test";
import assert from "node:assert/strict";
import { AVATAR_COLORS, avatarColor, initials } from "./avatar.ts";

const lum = (hex: string) => {
  const c = [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16) / 255).map((v) => (v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4));
  return 0.2126 * c[0]! + 0.7152 * c[1]! + 0.0722 * c[2]!;
};

test("every avatar colour carries white text at 4.5:1", () => {
  for (const c of AVATAR_COLORS) {
    const ratio = 1.05 / (lum(c) + 0.05);
    assert.ok(ratio >= 4.5, `${c}: ${ratio.toFixed(2)}`);
  }
});

test("avatarColor is stable and initials are sensible", () => {
  assert.equal(avatarColor("alice"), avatarColor("Alice"));
  assert.equal(initials("alice"), "A");
  assert.equal(initials("Dan Molik"), "DM");
  assert.equal(initials("agent-bob"), "AB");
  assert.equal(initials(""), "?");
});
