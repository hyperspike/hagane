import { test } from "node:test";
import assert from "node:assert/strict";
import { calledLabel, groupStatus, memberLabel, pipeline, type PipelineJob } from "./pipeline.ts";

const job = (id: number, key: string, needs: string[] = [], over: Partial<PipelineJob> = {}): PipelineJob => ({
  id,
  key,
  name: key,
  status: "success",
  needs,
  ...over,
});

test("pipeline puts each job a column after what it needs, a matrix in one node", () => {
  const g = pipeline([
    job(1, "lint"),
    job(2, "build", [], { name: "build (a)" }),
    job(3, "build", [], { name: "build (b)", status: "running" }),
    job(4, "test", ["build"]),
    job(5, "deploy", ["test", "lint", "gone"]),
    job(6, "docs", ["lint"]),
  ]);
  assert.deepEqual(
    g.columns.map((c) => c.map((n) => `${n.key}:${n.jobs.length}:${n.status}`)),
    [["lint:1:success", "build:2:running"], ["docs:1:success", "test:1:success"], ["deploy:1:success"]],
  );
  assert.deepEqual(g.columns[2]![0]!.needs, ["test", "lint"]);
  assert.deepEqual(
    g.edges.map((e) => `${e.from}>${e.to}`),
    ["build>test", "test>deploy", "lint>deploy", "lint>docs"],
  );
});

test("pipeline orders a column by the rows of what it needs", () => {
  const g = pipeline([job(1, "a"), job(2, "b"), job(3, "after-b", ["b"]), job(4, "after-a", ["a"])]);
  assert.deepEqual(
    g.columns[1]!.map((n) => n.key),
    ["after-a", "after-b"],
  );
});

test("pipeline keeps a call's jobs in its node, not as nodes of their own", () => {
  const g = pipeline([
    job(1, "build"),
    job(2, "deploy", ["build"], { uses: "./.github/workflows/d.yml" }),
    job(3, "push", [], { parent_id: 2, name: "deploy / push" }),
    job(4, "x", ["push"], { parent_id: 3, name: "deploy / push / x" }),
  ]);
  assert.deepEqual(
    g.columns.map((c) => c.map((n) => n.key)),
    [["build"], ["deploy"]],
  );
  assert.deepEqual(
    g.columns[1]![0]!.called.map((j) => j.id),
    [3, 4],
  );
});

test("pipeline survives a cycle", () => {
  const g = pipeline([job(1, "a", ["b"]), job(2, "b", ["a"])]);
  assert.equal(g.columns.flat().length, 2);
});

test("groupStatus", () => {
  assert.equal(groupStatus(["success", "running", "failure"]), "running");
  assert.equal(groupStatus(["success", "queued", "blocked"]), "queued");
  assert.equal(groupStatus(["failure", "blocked"]), "blocked");
  assert.equal(groupStatus(["success", "failure", "cancelled"]), "failure");
  assert.equal(groupStatus(["success", "skipped"]), "success");
  assert.equal(groupStatus(["skipped", "skipped"]), "skipped");
});

test("memberLabel", () => {
  assert.equal(memberLabel("build", "build (linux, 1.25)"), "(linux, 1.25)");
  assert.equal(memberLabel("build", "Build on linux"), "Build on linux");
});

test("calledLabel", () => {
  assert.equal(calledLabel("deploy", "deploy / push / x"), "push / x");
  assert.equal(calledLabel("deploy", "other"), "other");
});
