import { test } from "node:test";
import assert from "node:assert/strict";
import { jobTree, workflowFile } from "./actions.ts";

test("workflowFile", () => {
  assert.equal(workflowFile(".github/workflows/ci.yml"), "ci.yml");
  assert.equal(workflowFile(`acme/handbook/.github/workflows/scan.yml@${"a".repeat(40)}`), "scan.yml (required, from acme/handbook)");
  assert.equal(workflowFile("acme/handbook/.forgejo/workflows/lint.yaml@refs/tags/v1"), "lint.yaml (required, from acme/handbook)");
});

test("jobTree puts called jobs under their caller, by their own names", () => {
  const jobs = [
    { id: 1, name: "build" },
    { id: 2, name: "deploy" },
    { id: 3, name: "after" },
    { id: 4, name: "deploy / push", parent_id: 2 },
    { id: 5, name: "deploy / push / x", parent_id: 4 },
    { id: 6, name: "lost", parent_id: 99 },
  ];
  assert.deepEqual(
    jobTree(jobs).map((x) => `${x.depth} ${x.label}`),
    ["0 build", "0 deploy", "1 push", "2 x", "0 after", "0 lost"],
  );
});
