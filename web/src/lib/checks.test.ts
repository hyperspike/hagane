import { test } from "node:test";
import assert from "node:assert/strict";
import { percent, runState, runWords, safeTarget, summary, testWords } from "./checks.ts";
import type { CheckRun, CombinedStatus } from "@/api/types";

const st = (...states: string[]) => ({ sha: "a", state: "pending", statuses: states.map((state) => ({ state })) }) as CombinedStatus;

test("summary: worst first, only what is there", () => {
  assert.equal(summary(st("success", "failure", "success", "pending")), "1 failed, 1 pending, 2 passed");
  assert.equal(summary(st("success")), "1 passed");
});
test("details links: web addresses only", () => {
  assert.equal(safeTarget("https://ci.example/1"), "https://ci.example/1");
  assert.equal(safeTarget("javascript:alert(1)"), "");
  assert.equal(safeTarget(""), "");
});

test("a check run's words and state", () => {
  const r = (status: CheckRun["status"], conclusion?: CheckRun["conclusion"]) => ({ status, ...(conclusion ? { conclusion } : {}) }) as CheckRun;
  assert.equal(runWords(r("queued")), "Queued");
  assert.equal(runWords(r("completed", "timed_out")), "Timed out");
  assert.equal(runState(r("in_progress")), "pending");
  assert.equal(runState(r("completed", "neutral")), "success");
  assert.equal(runState(r("completed", "cancelled")), "error");
  assert.equal(runState(r("completed", "action_required")), "failure");
});

test("percent and testWords", () => {
  assert.equal(percent(0, 0), "–");
  assert.equal(percent(999, 1000), "99.9%");
  assert.equal(percent(1, 3), "33.3%");
  assert.equal(testWords({ total: 3, failed: 1, errored: 0, skipped: 1 }), "3 tests: 1 failed, 1 skipped");
  assert.equal(testWords({ total: 1, failed: 0, errored: 0, skipped: 0 }), "1 test, all passed");
});
