import { test } from "node:test";
import assert from "node:assert/strict";
import { lengthWords, timeLeft } from "./overrides.ts";

test("timeLeft", () => {
  const now = Date.parse("2026-12-25T12:00:00Z");
  assert.equal(timeLeft("2026-12-25T12:25:00Z", now), "25 minutes left");
  assert.equal(timeLeft("2026-12-25T13:05:00Z", now), "1 hour 5 minutes left");
  assert.equal(timeLeft("2026-12-25T14:00:00Z", now), "2 hours left");
  assert.equal(timeLeft("2026-12-25T12:00:30Z", now), "1 minute left");
  assert.equal(timeLeft("2026-12-25T11:59:00Z", now), "ended");
});

test("lengthWords", () => {
  assert.deepEqual([15, 60, 120, 240].map(lengthWords), ["15 minutes", "1 hour", "2 hours", "4 hours"]);
});
