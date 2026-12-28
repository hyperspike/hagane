import assert from "node:assert/strict";
import { test } from "node:test";
import { dollars, dollarsInput, modelsInput, open, parseDollars, parseModels, reasonText } from "./agenttasks.ts";

test("costs read as dollars", () => {
  assert.equal(dollars(0), "$0.00");
  assert.equal(dollars(20_000_000), "$20.00");
  assert.equal(dollars(1_234_567_890), "$1,234.57");
  assert.equal(dollars(420_000), "$0.42");
  assert.equal(dollars(500), "$0.0005");
  assert.equal(dollars(1), "$0.000001");
});

test("dollars typed in", () => {
  assert.equal(parseDollars(""), 0);
  assert.equal(parseDollars("20"), 20_000_000);
  assert.equal(parseDollars("$0.25"), 250_000);
  assert.equal(parseDollars("1,000.5"), 1_000_500_000);
  assert.equal(parseDollars("0.000001"), 1);
  for (const bad of ["-1", "abc", "1.0000001", "1e3", "."]) assert.ok(Number.isNaN(parseDollars(bad)), bad);
  assert.equal(parseDollars(dollarsInput(12_500_000)), 12_500_000);
  assert.equal(dollarsInput(0), "");
});

test("states and reasons", () => {
  assert.ok(open("held") && open("running") && !open("failed"));
  assert.match(reasonText("held", "budget"), /monthly budget/);
  assert.match(reasonText("held", "concurrency"), /at once/);
  assert.match(reasonText("failed", "budget"), /over its cap/);
  assert.match(reasonText("failed", "model"), /allowlist/);
  assert.match(reasonText("failed", "no_workflow"), /only on Actions/);
  assert.equal(reasonText("succeeded", "Fixed the null check."), "Fixed the null check.");
});

test("model allowlists typed in", () => {
  assert.deepEqual(parseModels(" anthropic/claude-*\n\nbedrock/claude-sonnet-4-5* , openai/gpt-4.1\n"), ["anthropic/claude-*", "bedrock/claude-sonnet-4-5*", "openai/gpt-4.1"]);
  assert.deepEqual(parseModels("  \n"), []);
  assert.equal(modelsInput(["a/b", "c/d"]), "a/b\nc/d");
  assert.equal(modelsInput(undefined), "");
});
