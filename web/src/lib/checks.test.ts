import { test } from "node:test";
import assert from "node:assert/strict";
import { runState, runWords, safeTarget, summary } from "./checks.ts";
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
