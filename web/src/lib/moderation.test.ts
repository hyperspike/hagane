import { test } from "node:test";
import assert from "node:assert/strict";
import { actionsFor, categoryLabel, hiddenAs, routeOf, targetLink } from "./moderation.ts";

test("routeOf", () => {
  assert.equal(routeOf("comment", "abuse"), "maintainers");
  assert.equal(routeOf("issue", "off_topic"), "maintainers");
  assert.equal(routeOf("issue", "other"), "maintainers");
  assert.equal(routeOf("comment", "spam"), "admins");
  assert.equal(routeOf("issue", "malware"), "admins");
  assert.equal(routeOf("user", "abuse"), "admins");
  assert.equal(routeOf("repo", "other"), "admins");
});

test("actionsFor", () => {
  const comment = { target: { kind: "comment" as const, label: "a/b#1", repo: "a/b", number: 1, comment_id: "c" }, subject: "eve" };
  assert.deepEqual(actionsFor(comment, false), ["none", "hide", "lock", "block"]);
  assert.deepEqual(actionsFor(comment, true), ["none", "hide", "lock", "block", "suspend"]);
  const issue = { target: { kind: "issue" as const, label: "a/b#1", repo: "a/b", number: 1 }, subject: "eve" };
  assert.deepEqual(actionsFor(issue, false), ["none", "lock", "block"]);
  const pkg = { target: { kind: "package" as const, label: "a/b" } };
  assert.deepEqual(actionsFor(pkg, true), ["none"]);
  const user = { target: { kind: "user" as const, label: "eve", login: "eve" }, subject: "eve" };
  assert.deepEqual(actionsFor(user, true), ["none", "suspend"]);
});

test("targetLink", () => {
  assert.deepEqual(targetLink({ kind: "user", label: "eve", login: "eve" }), { name: "owner", params: { owner: "eve" } });
  const c = targetLink({ kind: "comment", label: "a/b#3", repo: "a/b", number: 3, comment_id: "x" }) as { hash?: string };
  assert.equal(c.hash, "#comment-x");
  assert.equal(targetLink({ kind: "package", label: "a/b" }), null);
});

test("words", () => {
  assert.equal(categoryLabel("sensitive_data"), "Sensitive data");
  assert.equal(hiddenAs("off_topic"), "as off-topic");
});
