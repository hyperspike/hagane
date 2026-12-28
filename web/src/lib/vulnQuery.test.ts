import { test } from "node:test";
import assert from "node:assert/strict";
import { vulnParams } from "./vulnQuery.ts";

test("vulnParams leaves out empty filters", () => {
  assert.deepEqual(vulnParams({ kind: "", severity: "high", state: "open", reachable: "", repo: "", minAge: 0, maxAge: 7 }), {
    severity: "high",
    state: "open",
    max_age_days: 7,
  });
  assert.deepEqual(vulnParams({ reachable: "true", repo: "acme/widgets", minAge: 30 }), { reachable: "true", repo: "acme/widgets", min_age_days: 30 });
});
