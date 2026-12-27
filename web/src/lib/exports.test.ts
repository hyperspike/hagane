import { test } from "node:test";
import assert from "node:assert/strict";
import { exportProgress, exportState, partURL } from "./exports.ts";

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
