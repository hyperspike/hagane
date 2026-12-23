import { test } from "node:test";
import assert from "node:assert/strict";
import type { ActivityItem } from "../api/types.ts";
import { detail, group, icon, isLeaving, memberPlace, pushCommits, pushRange, refName, verb } from "./activity.ts";

let n = 0;
function item(type: string, subject: Partial<ActivityItem["subject"]>, at: string, login = "bob", repo = "r1"): ActivityItem {
  n++;
  return {
    id: `00000000-0000-4000-8000-${String(n).padStart(12, "0")}`,
    at,
    type,
    actor: { login, kind: "user" },
    repository: { id: repo, full_name: "acme/widgets", visibility: "private" },
    subject: { kind: "issue", ...subject } as ActivityItem["subject"],
  };
}

test("verb and icon", () => {
  assert.equal(verb(item("issue.opened", {}, "2026-12-22T10:00:00Z")), "opened issue");
  assert.equal(verb(item("issue.closed", { state_reason: "not_planned" }, "2026-12-22T10:00:00Z")), "closed as not planned");
  assert.equal(verb(item("pull.opened", { kind: "pull", draft: true }, "2026-12-22T10:00:00Z")), "opened draft pull request");
  const approved = item("pull_review.submitted", { kind: "review", review: { id: "x", state: "approved", excerpt: "" } }, "2026-12-22T10:00:00Z");
  assert.equal(verb(approved), "approved");
  assert.equal(icon(approved), "check");
  const tag = item("push.created", { kind: "push", ref: "refs/tags/v1", ref_kind: "tag" }, "2026-12-22T10:00:00Z");
  assert.equal(verb(tag), "created tag");
  assert.equal(icon(tag), "tag");
  assert.equal(icon(item("pull.merged", { kind: "pull" }, "2026-12-22T10:00:00Z")), "git-merge");
  assert.equal(verb(item("pull.edited", { kind: "pull" }, "2026-12-22T10:00:00Z")), "updated");
});

test("changes to repos and people", () => {
  const at = "2026-12-22T10:00:00Z";
  const words = (it: ActivityItem) => [verb(it), it.subject.member?.login, memberPlace(it), detail(it)].join("|");
  const repo = (type: string, s: Partial<ActivityItem["subject"]>) => item(type, { kind: "repo", name: "tools", ...s }, at);
  assert.equal(detail(repo("repo.renamed", { from: "tool" })), "from tool to tools");
  assert.equal(detail(repo("repo.visibility_changed", { from: "public", visibility: "private" })), "private");
  assert.equal(detail(repo("repo.forked", {})), ""); // a source the viewer can't see
  assert.equal(verb(repo("repo.imported", {})), "imported");
  assert.equal(detail(repo("repo.archived", {})), "");
  assert.equal(icon(repo("repo.forked", {})), "repo-forked");
  assert.equal(icon(repo("repo.created", {})), "repo");
  const member = (type: string, s: Partial<ActivityItem["subject"]> = {}, login = "alice") =>
    item(type, { kind: "member", member: { login: "dave", kind: "user" }, ...s }, at, login);
  assert.equal(words(member("member.added", { role: "owner" })), "added|dave|to|as owner");
  assert.equal(words(member("member.role_changed", { role: "write", from: "read" })), "changed the role of|dave|in|from read to write");
  assert.equal(words(member("member.removed")), "removed|dave|from|");
  assert.equal(words(member("member.removed", {}, "dave")), "left|dave||");
  assert.equal(words(member("team_member.added", { role: "member" })), "added|dave|to|");
  assert.equal(isLeaving(member("member.added", {}, "dave")), false);
  assert.equal(icon(member("team_member.added")), "people");
});

test("refName", () => {
  assert.equal(refName("refs/heads/feature/x"), "feature/x");
  assert.equal(refName("refs/tags/v1.2"), "v1.2");
  assert.equal(refName(undefined), "");
});

test("group folds a run of pushes to one ref by one actor within an hour", () => {
  const push = (at: string, before: string, after: string, ref = "refs/heads/main", login = "bob") =>
    item("push.updated", { kind: "push", ref, ref_kind: "branch", before, after }, at, login);
  const items = [
    push("2026-12-22T12:00:00Z", "c", "d"),
    push("2026-12-22T11:40:00Z", "b", "c"),
    push("2026-12-22T11:10:00Z", "a", "b"),
    push("2026-12-22T10:30:00Z", "z", "a"), // over an hour before the run's newest
    push("2026-12-22T10:20:00Z", "y", "z", "refs/heads/dev"), // another ref
    push("2026-12-22T10:10:00Z", "x", "y", "refs/heads/dev", "alice"), // another actor
    item("issue.opened", {}, "2026-12-22T10:05:00Z"),
  ];
  const lines = group(items);
  assert.deepEqual(
    lines.map((l) => 1 + l.more.length),
    [3, 1, 1, 1, 1],
  );
  assert.deepEqual(pushRange(lines[0]!), { before: "a", after: "d" });
});

test("pushCommits: the newest first, and the rest counted when the server counts", () => {
  const c = (sha: string) => ({ sha, message: `m ${sha}` });
  const a = item("push.updated", { kind: "push", total_commits: 4, commits: [c("4"), c("3"), c("2")] }, "2026-12-22T12:00:00Z");
  const b = item("push.updated", { kind: "push", total_commits: 2, commits: [c("1"), c("0")] }, "2026-12-22T11:59:00Z");
  const got = pushCommits({ item: a, more: [b] });
  assert.deepEqual(
    got.commits.map((x) => x.sha),
    ["4", "3", "2"],
  );
  assert.equal(got.more, 3);
  assert.equal(got.total, 6);
  const uncounted = pushCommits({ item: item("push.updated", { kind: "push" }, "2026-12-22T12:00:00Z"), more: [] });
  assert.deepEqual(uncounted, { commits: [], more: 0, total: undefined });
});
