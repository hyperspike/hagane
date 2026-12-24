import { test } from "node:test";
import assert from "node:assert/strict";
import { asksLfs, blockers, broughtText, canRegister, expiresSoon, leftOutLines, repoText, sizeText, waitingText } from "./imports.ts";

test("what keeps an import from starting", () => {
  const lfs = { source: "old/a", state: "planned" as const, plan: [{ level: "warning" as const, code: "lfs_off", message: "LFS" }] };
  const taken = { source: "old/b", state: "planned" as const, plan: [{ level: "error" as const, code: "name_taken", message: "Taken." }] };
  assert.deepEqual(blockers({ accept_missing_lfs: false, repos: [lfs, taken] }), ["old/b: Taken.", "old/a: accept that its Git LFS files won't come over."]);
  assert.deepEqual(blockers({ accept_missing_lfs: true, repos: [lfs] }), []);
  // One that has arrived isn't started again.
  assert.deepEqual(blockers({ accept_missing_lfs: false, repos: [{ ...lfs, state: "imported" }] }), []);
});

test("when to ask about Git LFS files", () => {
  const r = { state: "planned" as const, phase: "repo" as const, plan: [] };
  assert.equal(asksLfs({ repos: [r] }), false);
  assert.equal(asksLfs({ repos: [r, { ...r, plan: [{ level: "info", code: "lfs", message: "LFS" }] }] }), true);
  // Its plan didn't see them, as only the root .gitattributes is read.
  assert.equal(asksLfs({ repos: [{ ...r, state: "failed", phase: "lfs" }] }), true);
});

test("where a repo stands", () => {
  assert.equal(repoText({ state: "importing", phase: "scan", problem: "", plan: [] }), "Scanning its history for secrets");
  assert.equal(repoText({ state: "importing", phase: "git", problem: "GitHub's rate limit", plan: [] }), "Waiting to try again");
  assert.equal(repoText({ state: "planned", phase: "repo", problem: "", plan: [{ level: "error", code: "x", message: "x" }] }), "Can't start");
});

test("sizes, expiry and hosts", () => {
  assert.equal(sizeText(12), "12 KB");
  assert.equal(sizeText(1536), "1.5 MB");
  assert.equal(sizeText(3 * 1024 * 1024), "3.0 GB");
  const now = Date.parse("2026-12-23T00:00:00Z");
  assert.equal(expiresSoon("2027-01-02T00:00:00Z", now), true);
  assert.equal(expiresSoon("2027-02-02T00:00:00Z", now), false);
  assert.equal(expiresSoon(undefined, now), false);
  assert.equal(canRegister("https://acme.ghe.com"), false);
  assert.equal(canRegister("https://github.com.evil.test"), false);
  assert.equal(canRegister("https://git.acme.test"), false);
});

test("what came over leaves out what there was none of", () => {
  assert.equal(broughtText({ issues: { source: 1200, arrived: 1200 }, comments: { source: 1, arrived: 1 }, labels: { source: 0, arrived: 0 } }), "1,200 issues, 1 comment");
  assert.equal(broughtText({ pulls: { source: 1, arrived: 1 }, reviews: { source: 2, arrived: 2 }, line_comments: { source: 1, arrived: 1 } }), "1 pull request, 2 reviews, 1 line comment");
  assert.equal(broughtText({}), "");
});

test("leftOutLines and waitingText", () => {
  assert.deepEqual(leftOutLines({ left_out: [{ kind: "sub_issue", count: 2, why: "Not here." }, { kind: "project", count: 0, why: "No permission." }] }),
    ["2 sub-issues: Not here.", "Its projects: No permission."]);
  assert.deepEqual(leftOutLines({}), []);
  assert.equal(waitingText({ sub_issues: { source: 3, arrived: 1, waiting: 1 } }), "1 sub-issue or link waits for another repository of the import, and comes when it does.");
  assert.equal(waitingText({}), "");
});
