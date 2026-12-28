import { test } from "node:test";
import assert from "node:assert/strict";
import { isWorkflowPath, offsetOf, tally, where } from "./workflowLint.ts";

test("isWorkflowPath", () => {
  assert.ok(isWorkflowPath(".github/workflows/ci.yml"));
  assert.ok(isWorkflowPath(".forgejo/workflows/x.yaml"));
  assert.ok(isWorkflowPath(".gitea/workflows/x.yml"));
  assert.ok(!isWorkflowPath(".github/workflows/sub/x.yml"));
  assert.ok(!isWorkflowPath(".github/workflows/x.json"));
  assert.ok(!isWorkflowPath("ci/.github/workflows/x.yml"));
});

test("offsetOf", () => {
  const t = "on: push\njobs:\n  é: 1\n";
  assert.equal(offsetOf(t, 1, 1), 0);
  assert.equal(offsetOf(t, 2, 3), 11);
  assert.equal(t.slice(offsetOf(t, 3, 6)), "1\n");
  assert.equal(offsetOf(t, 2, 99), 14);
  assert.equal(offsetOf(t, 99, 1), t.length);
  assert.equal(offsetOf(t, 0, 0), 0);
});

test("where and tally", () => {
  assert.equal(where({ line: 3, column: 5 }), "Line 3, column 5");
  assert.equal(where({ line: 0, column: 0 }), "The file");
  assert.equal(tally([{ severity: "error" }, { severity: "warning" }, { severity: "error" }]), "2 errors, 1 warning");
  assert.equal(tally([]), "");
});
