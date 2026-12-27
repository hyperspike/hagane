import { test } from "node:test";
import assert from "node:assert/strict";
import { exportProgress, exportState, holdPartURL, importPeople, importProgress, importState, partOrder, partURL } from "./exports.ts";

test("exportState", () => {
  assert.equal(exportState({ state: "finished", error: "" }), "Ready to download");
  assert.equal(exportState({ state: "running", error: "gitdb went away" }), "Being written, after a failure");
});

test("exportProgress", () => {
  assert.equal(exportProgress({ units: 0, units_done: 0, counts: {} }), "starting");
  assert.equal(exportProgress({ units: 7, units_done: 3, counts: { repos: 1 } }), "3 of 7 parts of the organization, 1 repository so far");
});

test("partURL", () => {
  assert.equal(partURL("acme", "x-1", 2), "/api/v1/orgs/acme/exports/x-1/parts/2");
});

test("holdPartURL", () => {
  assert.equal(holdPartURL("acme", "h-1", "x-1", 3), "/api/v1/enterprises/acme/legal-holds/h-1/exports/x-1/parts/3");
});

test("importState", () => {
  assert.equal(importState({ state: "uploading", error: "", parts: 3, parts_here: 1 }), "Waiting for its parts: 1 of 3 here");
  assert.equal(importState({ state: "running", error: "lost", parts: 1, parts_here: 1 }), "Being brought in, after a failure");
  assert.equal(importState({ state: "finished", error: "", parts: 1, parts_here: 1 }), "Brought in");
});

test("importProgress", () => {
  assert.equal(importProgress({ units: 0, units_done: 0, counts: {} }), "checking the parts");
  assert.equal(importProgress({ units: 9, units_done: 4, counts: { repos: 2 } }), "4 of 9 steps, 2 repositories so far");
});

test("importPeople", () => {
  assert.equal(importPeople({}), "nobody yet");
  assert.equal(importPeople({ unmapped: 2, same: 1 }), "1 account matched by login, 2 kept as names from the export");
});

test("partOrder", () => {
  const f = (name: string) => ({ name });
  assert.deepEqual(partOrder([f("acme-export-1a2b-0002.tar"), f("acme-export-1a2b-0010.tar"), f("acme-export-1a2b-0001.tar")]).map((x) => x.name), [
    "acme-export-1a2b-0001.tar",
    "acme-export-1a2b-0002.tar",
    "acme-export-1a2b-0010.tar",
  ]);
  assert.deepEqual(partOrder([f("b"), f("a.tar")]).map((x) => x.name), ["b", "a.tar"]);
});
