import { test } from "node:test";
import assert from "node:assert/strict";
import { communitiesById, edgeLabel, formatCount, groupNeighbors, hubScore, isNoGraph, kindLabel, byFile, keyName, layoutSubgraph, parseAnswer, pathSentence, reportState, searchMode, share, topKinds } from "./graph.ts";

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

test("edgeLabel", () => {
  assert.equal(edgeLabel("out", "calls"), "Calls");
  assert.equal(edgeLabel("in", "calls"), "Called by");
  assert.equal(edgeLabel("in", "contains"), "Contained in");
  assert.equal(edgeLabel("in", "generated_from"), "Generates");
  assert.equal(edgeLabel("out", "routes_to"), "Routes to");
  assert.equal(edgeLabel("in", "routes_to"), "Routes to (incoming)");
});

test("groupNeighbors", () => {
  const n = (direction: "in" | "out", edge_kind: string, name: string) => ({ direction, edge_kind, name });
  const gs = groupNeighbors([
    n("out", "references", "Store"),
    n("in", "routes_to", "GET /"),
    n("in", "calls", "Validate"),
    n("out", "calls", "Get"),
    n("in", "calls", "main"),
    n("in", "tests", "TestOpen"),
    n("out", "an_edge", "x"),
  ]);
  assert.deepEqual(
    gs.map((g) => [g.label, g.items.map((i) => i.name).join(",")]),
    [
      ["Called by", "Validate,main"],
      ["Calls", "Get"],
      ["Tested by", "TestOpen"],
      ["References", "Store"],
      ["Routes to (incoming)", "GET /"],
      ["An edge", "x"],
    ],
  );
  assert.deepEqual(groupNeighbors([]), []);
});

test("layoutSubgraph", () => {
  // main -> Open -> Store; Validate -> Open; Handle -> Validate; pg -> Store (reached only through a turn).
  const edges = [
    { src: "main", dst: "Open" },
    { src: "Open", dst: "Store" },
    { src: "Validate", dst: "Open" },
    { src: "Handle", dst: "Validate" },
    { src: "pg", dst: "Store" },
    { src: "Open", dst: "Open" },
  ];
  const l = layoutSubgraph("Open", ["Store", "main", "Validate", "Handle", "pg", "lost"], edges);
  const at = (k: string) => [l.nodes.get(k)?.column, l.nodes.get(k)?.row];
  assert.deepEqual(at("Open"), [0, 0]);
  assert.deepEqual(at("Store"), [1, 0]);
  assert.deepEqual(at("main"), [-1, 0]);
  assert.deepEqual(at("Validate"), [-1, 1]);
  assert.deepEqual(at("Handle"), [-2, 0]);
  assert.deepEqual(at("pg"), [2, 0]);
  assert.equal(l.nodes.has("lost"), false);
  assert.deepEqual(l.columns, [-2, -1, 0, 1, 2]);
  assert.equal(l.rows, 2);
  // A node reached both ways takes the nearer side; outgoing on a tie.
  const both = layoutSubgraph("a", ["b"], [{ src: "a", dst: "b" }, { src: "b", dst: "a" }]);
  assert.equal(both.nodes.get("b")?.column, 1);
});

test("pathSentence", () => {
  assert.equal(pathSentence("forward", "main", "Open"), "main reaches Open.");
  assert.equal(pathSentence("reverse", "main", "Open"), "Open reaches main.");
  assert.equal(pathSentence("converging", "a", "b", "Store"), "a and b both reach Store.");
  assert.equal(pathSentence("diverging", "a", "b"), "A common node reaches both a and b.");
  assert.equal(pathSentence(undefined, "a", "b"), "");
});

test("parseAnswer", () => {
  const text = [
    "nodes (best first):",
    "internal/server::FakeGraph.Impact [method] internal/server/fakegraph.go:130  func (g *FakeGraph) Impact()",
    "internal/server/caches.go [file] internal/server/caches.go",
    "source:",
    "--- internal/server::FakeGraph.Impact  internal/server/fakegraph.go:130-138",
    "func (g *FakeGraph) Impact() {",
    "\treturn",
    "[lines 139-246 left out: graph_source internal/server::FakeGraph.Impact]",
    "",
    "edges:",
    "internal/graphsvc::Service.Impact -calls-> internal/graphsvc::impact",
    "internal/server::Graph.Impact -indirect_call-> internal/server::FakeGraph.Impact (inferred 90)",
    "budget reached",
  ].join("\n");
  const a = parseAnswer(text);
  assert.deepEqual(a.nodes, [
    { key: "internal/server::FakeGraph.Impact", kind: "method", file: "internal/server/fakegraph.go", line: 130, text: "func (g *FakeGraph) Impact()" },
    { key: "internal/server/caches.go", kind: "file", file: "internal/server/caches.go", line: undefined, text: "" },
  ]);
  assert.equal(a.sources.length, 1);
  assert.deepEqual(a.sources[0], {
    key: "internal/server::FakeGraph.Impact", file: "internal/server/fakegraph.go", start: 130, end: 138,
    lines: ["func (g *FakeGraph) Impact() {", "\treturn"], omitted: ["lines 139-246 left out: graph_source internal/server::FakeGraph.Impact"],
  });
  assert.deepEqual(a.edges[1], { src: "internal/server::Graph.Impact", kind: "indirect_call", dst: "internal/server::FakeGraph.Impact", note: "inferred 90" });
  assert.deepEqual(a.other, ["budget reached"]);
  assert.equal(keyName("internal/server::Graph.Impact"), "Graph.Impact");
  assert.equal(keyName("README.md"), "README.md");
});

test("byFile and searchMode", () => {
  const m = [{ file: "a", line: 1 }, { file: "a", line: 9 }, { file: "b", line: 2 }];
  assert.deepEqual(byFile(m).map((g) => [g.file, g.matches.map((x) => x.line)]), [["a", [1, 9]], ["b", [2]]]);
  assert.deepEqual(byFile([]), []);
  assert.equal(searchMode("text"), "text");
  assert.equal(searchMode("meaning"), "meaning");
  assert.equal(searchMode("bogus"), "names");
});
