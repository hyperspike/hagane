import { test } from "node:test";
import assert from "node:assert/strict";
import { ansi, groups } from "./joblog.ts";
import { duration, refWords } from "./actions.ts";

test("ansi", () => {
  assert.deepEqual(ansi("\x1b[32mok\x1b[0m  done"), [{ text: "ok", cls: "ansi-green" }, { text: "  done" }]);
  assert.deepEqual(ansi("\x1b[1;91mERR\x1b[22m x"), [{ text: "ERR", cls: "ansi-red ansi-bold" }, { text: " x", cls: "ansi-red" }]);
  assert.deepEqual(ansi("a\x1b[2Kb\x07c"), [{ text: "abc" }]);
  assert.deepEqual(ansi("<b>&amp;</b>"), [{ text: "<b>&amp;</b>" }]);
});

test("groups", () => {
  const L = (index: number, content: string) => ({ index, at: "t", content });
  const g = groups([L(0, "before"), L(1, "##[group]Run make"), L(2, "make: ok"), L(3, "##[endgroup]"), L(4, "##[error]exit 1"), L(5, "after")]);
  assert.deepEqual(
    g.map((x) => [x.title, x.lines.map((l) => [l.index, l.spans.map((s) => s.text).join(""), l.kind ?? ""])]),
    [
      [undefined, [[0, "before", ""]]],
      ["Run make", [[2, "make: ok", ""]]],
      [undefined, [[4, "exit 1", "error"], [5, "after", ""]]],
    ],
  );
});

test("workflow commands", () => {
  const L = (index: number, content: string) => ({ index, at: "t", content });
  const g = groups([L(0, "::group::Install"), L(1, "npm ci"), L(2, "::endgroup::"), L(3, "::error file=a.go,line=3::bad")]);
  assert.deepEqual(g.map((x) => [x.title, x.lines.map((l) => [l.spans.map((s) => s.text).join(""), l.kind ?? ""])]), [["Install", [["npm ci", ""]]], [undefined, [["bad", "error"]]]]);
});

test("words", () => {
  assert.deepEqual(refWords("refs/pull/7/head"), { text: "#7", pull: 7 });
  assert.deepEqual(refWords("refs/heads/feature/x"), { text: "feature/x", branch: "feature/x" });
  assert.equal(duration("2026-01-01T00:00:00Z", "2026-01-01T00:01:30Z"), "1m 30s");
  assert.equal(duration("2026-01-01T00:00:00Z", "2026-01-01T02:05:00Z"), "2h 5m");
});
