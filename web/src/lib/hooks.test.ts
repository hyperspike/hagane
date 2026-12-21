import { test } from "node:test";
import assert from "node:assert/strict";
import { describeEvents, fromChoice, toChoice } from "./hooks.ts";

test("choice: everything, families and exact types round-trip", () => {
  assert.deepEqual(toChoice(["*"]), { all: true, groups: [], other: "" });
  const c = toChoice(["pull.*", "issue.opened", "push.*", "deploy.*"]);
  assert.deepEqual(c, { all: false, groups: ["pull.*", "push.*"], other: "issue.opened deploy.*" });
  assert.deepEqual(fromChoice(c), { events: ["push.*", "pull.*", "issue.opened", "deploy.*"] });
});
test("choice: bad words are named, duplicates dropped", () => {
  assert.deepEqual(fromChoice({ all: false, groups: [], other: "issue.opened, Issue.Closed" }), { bad: "Issue.Closed" });
  assert.deepEqual(fromChoice({ all: false, groups: ["pull.*"], other: "pull.*" }), { events: ["pull.*"] });
  assert.deepEqual(fromChoice({ all: false, groups: [], other: "" }), { events: [] });
});
test("describe", () => {
  assert.equal(describeEvents(["*"]), "Everything");
  assert.equal(describeEvents(["push.*", "pull.merged"]), "Pushes, pull.merged");
  assert.equal(describeEvents(["push.*", "pull.*", "issue.*", "label.*"]), "Pushes, Pull requests and 2 more");
});
