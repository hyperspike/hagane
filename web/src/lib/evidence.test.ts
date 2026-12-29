import assert from "node:assert/strict";
import { test } from "node:test";
import { commitState, contentURL, evidenceFromHash, evidenceHash, lineDiff, MAX_EDITS, MISSING_WORDS, missingEvidence, planProgress, provenanceParts, SIGNATURE_WORDS, signatureShown } from "./evidence.ts";

test("the hash that opens evidence, both ways", () => {
  assert.equal(evidenceHash(3), "#evidence-3");
  assert.equal(evidenceFromHash("#evidence-3"), 3);
  assert.equal(evidenceFromHash("#evidence-0"), undefined);
  assert.equal(evidenceFromHash("#evidence-x"), undefined);
  assert.equal(evidenceFromHash("#issue-body"), undefined);
  assert.equal(evidenceFromHash(""), undefined);
});

test("planProgress counts checkboxes, not those in code", () => {
  assert.deepEqual(planProgress("- [x] canary\n- [ ] all\n* [X] tell\n1. [ ] numbered\n"), { done: 2, total: 4 });
  assert.deepEqual(planProgress("```\n- [x] in code\n```\n- [ ] out\n"), { done: 0, total: 1 });
  assert.deepEqual(planProgress("~~~~\n- [x] a\n~~~\n- [x] still code\n~~~~\n"), { done: 0, total: 0 });
  assert.deepEqual(planProgress("no boxes\n- [] not one\n-[x] nor this"), { done: 0, total: 0 });
  assert.deepEqual(planProgress("  - [x] nested\n"), { done: 1, total: 1 });
});

test("provenanceParts: only what is known", () => {
  assert.deepEqual(provenanceParts({ provenance: { agent: false } }), { agent: false });
  assert.deepEqual(provenanceParts({ provenance: { run: 12, job: "build", agent: false } }), { run: 12, job: "build", agent: false });
  assert.deepEqual(provenanceParts({ provenance: { agent_task: 4, agent: true } }), { task: 4, agent: true });
});

test("contentURL: the pull request's own path", () => {
  assert.equal(contentURL({ owner: "acme", repo: "a b" }, 7, false, 2, 3), "/api/ui/repos/acme/a%20b/issues/7/artifacts/2/versions/3/content");
  assert.equal(contentURL({ owner: "acme", repo: "w" }, 7, true, 2, 3), "/api/ui/repos/acme/w/pulls/7/artifacts/2/versions/3/content");
});

test("signatureShown: signed only when verified", () => {
  assert.equal(signatureShown({ state: "signed", verified: true }), "signed");
  assert.equal(signatureShown({ state: "signed", verified: false }), "unverified");
  assert.equal(SIGNATURE_WORDS[signatureShown({ state: "signed", verified: false })], "Signature not verified");
  assert.equal(signatureShown({ state: "pending", verified: false }), "pending");
  assert.equal(signatureShown({ state: "failed", verified: false }), "failed");
  assert.equal(signatureShown({ state: "unsigned", verified: false }), "unsigned");
});

test("missingEvidence: each piece of each evidence blocker, with its rule", () => {
  const got = missingEvidence([
    { kind: "approvals", ruleset: "review", ruleset_id: "1", evaluate: false, bypassed: false },
    {
      kind: "evidence",
      ruleset: "evidence",
      ruleset_id: "2",
      evaluate: true,
      bypassed: false,
      evidence: [
        { name: "Agent review", reason: "pending", signed: true, number: 3, version: 1 },
        { name: "Test plan", reason: "missing", signed: false },
      ],
    },
  ]);
  assert.deepEqual(
    got.map((x) => [x.key, x.item.name, x.item.reason, x.ruleset, x.evaluate]),
    [
      ["2:Agent review", "Agent review", "pending", "evidence", true],
      ["2:Test plan", "Test plan", "missing", "evidence", true],
    ],
  );
  assert.equal(MISSING_WORDS.pending, "waiting for signature");
});

test("commitState", () => {
  assert.equal(commitState({ commit_oid: null, outdated: false }), "none");
  assert.equal(commitState({ outdated: false }), "none");
  assert.equal(commitState({ commit_oid: "a".repeat(40), outdated: false }), "current");
  assert.equal(commitState({ commit_oid: "a".repeat(40), outdated: true }), "outdated");
});

const kinds = (rows: ReturnType<typeof lineDiff>) =>
  rows?.map((r) => (r.kind === "hunk" ? r.header : r.kind === "note" ? `! ${r.text}` : `${{ context: " ", add: "+", del: "-" }[r.kind]}${r.text}`));

test("lineDiff: nothing changed is no rows", () => {
  assert.deepEqual(lineDiff("a\nb\n", "a\nb\n"), []);
  assert.deepEqual(lineDiff("", ""), []);
});

test("lineDiff: a change in the middle, with three lines either side", () => {
  const a = "1\n2\n3\n4\n5\n6\n7\n8\n9\n";
  const b = "1\n2\n3\n4\nfive\n6\n7\n8\n9\n";
  assert.deepEqual(kinds(lineDiff(a, b)), ["@@ -2,7 +2,7 @@", " 2", " 3", " 4", "-5", "+five", " 6", " 7", " 8"]);
});

test("lineDiff: numbers on both sides", () => {
  const rows = lineDiff("a\nb\nc\n", "a\nx\nb\nc\n")!;
  const add = rows.find((r) => r.kind === "add");
  const after = rows.filter((r) => r.kind === "context").at(-1);
  assert.deepEqual(add, { kind: "add", newLine: 2, text: "x" });
  assert.deepEqual(after, { kind: "context", oldLine: 3, newLine: 4, text: "c" });
});

test("lineDiff: far-apart changes are separate hunks; near ones one", () => {
  const a = Array.from({ length: 30 }, (_, k) => `l${k + 1}`).join("\n");
  const far = a.replace("l2\n", "L2\n").replace("l28\n", "L28\n");
  assert.equal(lineDiff(a, far)!.filter((r) => r.kind === "hunk").length, 2);
  const near = a.replace("l10\n", "L10\n").replace("l15\n", "L15\n");
  assert.equal(lineDiff(a, near)!.filter((r) => r.kind === "hunk").length, 1);
});

test("lineDiff: from nothing, and to nothing", () => {
  assert.deepEqual(kinds(lineDiff("", "a\nb")), ["@@ -0,0 +1,2 @@", "+a", "+b"]);
  assert.deepEqual(kinds(lineDiff("a\nb\n", "")), ["@@ -1,2 +0,0 @@", "-a", "-b"]);
});

test("lineDiff: the shortest edit", () => {
  const rows = lineDiff("a\nb\nc\na\nb\nb\na\n", "c\nb\na\nb\na\nc\n")!;
  assert.equal(rows.filter((r) => r.kind === "add" || r.kind === "del").length, 5);
});

test("lineDiff: too different to diff", () => {
  const a = Array.from({ length: MAX_EDITS }, (_, k) => `a${k}`).join("\n");
  const b = Array.from({ length: MAX_EDITS }, (_, k) => `b${k}`).join("\n");
  assert.equal(lineDiff(a, b), undefined);
  assert.ok(lineDiff(a, a.replace("a5\n", "x\n")));
});

test("lineDiff: random texts come back whole, by the fewest edits", () => {
  let seed = 7;
  const rand = (n: number) => ((seed = (seed * 1103515245 + 12345) % 2 ** 31), seed % n);
  const lcs = (x: string[], y: string[]) => {
    const t = Array.from({ length: x.length + 1 }, () => new Array<number>(y.length + 1).fill(0));
    for (let i = 1; i <= x.length; i++) for (let j = 1; j <= y.length; j++) t[i]![j] = x[i - 1] === y[j - 1] ? t[i - 1]![j - 1]! + 1 : Math.max(t[i - 1]![j]!, t[i]![j - 1]!);
    return t[x.length]![y.length]!;
  };
  for (let round = 0; round < 300; round++) {
    const x = Array.from({ length: rand(12) }, () => "abcd"[rand(4)]!);
    const y = Array.from({ length: rand(12) }, () => "abcd"[rand(4)]!);
    const rows = lineDiff(x.join("\n"), y.join("\n"))!;
    const changes = rows.filter((r) => r.kind === "add" || r.kind === "del").length;
    assert.equal(changes, x.length + y.length - 2 * lcs(x, y), `${x} -> ${y}`);
    // Each hunk is the lines of either side its header says.
    for (let k = 0; k < rows.length; k++) {
      const h = rows[k]!;
      if (h.kind !== "hunk") continue;
      const part = [];
      for (let j = k + 1; j < rows.length && rows[j]!.kind !== "hunk"; j++) part.push(rows[j]!);
      const old = part.flatMap((r) => (r.kind === "context" || r.kind === "del" ? [r.text] : []));
      const now = part.flatMap((r) => (r.kind === "context" || r.kind === "add" ? [r.text] : []));
      assert.deepEqual(old, x.slice(Math.max(h.oldStart - 1, 0), Math.max(h.oldStart - 1, 0) + old.length), `old side of ${x} -> ${y}`);
      assert.deepEqual(now, y.slice(Math.max(h.newStart - 1, 0), Math.max(h.newStart - 1, 0) + now.length), `new side of ${x} -> ${y}`);
    }
  }
});
