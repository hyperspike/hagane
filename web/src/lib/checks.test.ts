import { test } from "node:test";
import assert from "node:assert/strict";
import { safeTarget, summary } from "./checks.ts";
import type { CombinedStatus } from "@/api/types";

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
