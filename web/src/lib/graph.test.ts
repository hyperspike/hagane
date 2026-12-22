import { test } from "node:test";
import assert from "node:assert/strict";
import { communitiesById, formatCount, hubScore, isNoGraph, kindLabel, reportState, share, topKinds } from "./graph.ts";

test("isNoGraph", () => {
  assert.equal(isNoGraph({ status: 404, problem: { code: "graph_not_built" } }), true);
  assert.equal(isNoGraph({ status: 404, problem: { code: "not_found" } }), false);
  assert.equal(isNoGraph({ status: 500, problem: { code: "graph_not_built" } }), false);
  assert.equal(isNoGraph({ status: 404, problem: undefined }), false);
  assert.equal(isNoGraph(undefined), false);
});

test("topKinds", () => {
  const by = { file: 42, function: 211, method: 164, type: 71, interface: 9, field: 102, route: 11, test: 8 };
  assert.deepEqual(topKinds(by, 4), [
    { kind: "function", count: 211 },
    { kind: "method", count: 164 },
    { kind: "field", count: 102 },
    { kind: "other", count: 71 + 11 + 9 + 8 },
  ]);
  // Few enough kinds show as they are; files and empty kinds never.
  assert.deepEqual(topKinds({ file: 3, type: 2, method: 2, table: 0 }), [
    { kind: "method", count: 2 },
    { kind: "type", count: 2 },
  ]);
  assert.deepEqual(topKinds({}), []);
});

test("share", () => {
  assert.equal(share(233, 233), 100);
  assert.equal(share(46, 233), 20);
  assert.equal(share(1, 10000), 2);
  assert.equal(share(0, 10), 0);
  assert.equal(share(5, 0), 0);
});

test("labels", () => {
  assert.equal(kindLabel("enum_member"), "enum member");
  assert.equal(formatCount(2203), "2,203");
  assert.equal(hubScore(9.44), "9.4×");
  assert.equal(hubScore(12.6), "13×");
  assert.equal(hubScore(undefined), "");
});

test("communitiesById", () => {
  const m = communitiesById([{ id: 0, label: "a", directory: "a", size: 1, files: 1 }]);
  assert.equal(m.get(0)?.label, "a");
  assert.equal(m.get(1), undefined);
});

test("reportState", () => {
  assert.equal(reportState({ analytics_pending: true, refreshing: true }), "pending");
  assert.equal(reportState({ analytics_pending: false, refreshing: true }), "refreshing");
  assert.equal(reportState({ analytics_pending: false, refreshing: false }), "ready");
});
