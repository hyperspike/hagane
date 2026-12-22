import { test } from "node:test";
import assert from "node:assert/strict";
import { workflowFile } from "./actions.ts";

test("workflowFile", () => {
  assert.equal(workflowFile(".github/workflows/ci.yml"), "ci.yml");
  assert.equal(workflowFile(`acme/handbook/.github/workflows/scan.yml@${"a".repeat(40)}`), "scan.yml (required, from acme/handbook)");
  assert.equal(workflowFile("acme/handbook/.forgejo/workflows/lint.yaml@refs/tags/v1"), "lint.yaml (required, from acme/handbook)");
});
