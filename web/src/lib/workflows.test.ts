import { test } from "node:test";
import assert from "node:assert/strict";
import { body, cronWords, initial, problems, type WorkflowInput } from "./workflows.ts";

const inputs: WorkflowInput[] = [
  { name: "target", type: "string", required: true, default: "prod" },
  { name: "dry", type: "boolean", required: false, default: "true" },
  { name: "level", type: "choice", required: false, options: ["low", "high"] },
  { name: "count", type: "number", required: false },
  { name: "env", type: "environment", required: false },
];

test("initial", () => {
  assert.deepEqual(initial(inputs), { target: "prod", dry: true, level: "low", count: "", env: "" });
  assert.equal(initial([{ name: "b", type: "boolean", required: false }]).b, false);
});

test("problems", () => {
  assert.deepEqual(problems(inputs, initial(inputs)), {});
  assert.deepEqual(problems(inputs, { ...initial(inputs), target: " ", count: "x", level: "mid" }), {
    target: "Required.",
    count: "Must be a number.",
    level: "Must be one of low, high.",
  });
});

test("body", () => {
  assert.deepEqual(body(inputs, { ...initial(inputs), dry: false, count: " 3 " }), { target: "prod", dry: "false", level: "low", count: "3" });
});

test("cronWords", () => {
  assert.equal(cronWords("0 3 * * *"), "Every day at 03:00 UTC");
  assert.equal(cronWords("30 9 * * 1-5"), "Weekdays at 09:30 UTC");
  assert.equal(cronWords("0 0 * * 0"), "Every Sunday at 00:00 UTC");
  assert.equal(cronWords("15 * * * *"), "Every hour at :15");
  assert.equal(cronWords("*/10 * * * *"), "Every 10 minutes");
  assert.equal(cronWords("30 */6 * * 1-5"), "Every 6 hours at :30 on weekdays (UTC)");
  assert.equal(cronWords("0 */2 * * *"), "Every 2 hours at :00 (UTC)");
  assert.equal(cronWords("0 0 1 * *"), "0 0 1 * *");
});
