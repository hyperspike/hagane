import { test } from "node:test";
import assert from "node:assert/strict";
import { grouped, offered, permWords } from "./rolePerms.ts";

test("offered and grouped", () => {
  const roles = [
    { level: "repo", permissions: ["repo.issues.read", "repo.fork"] },
    { level: "repo", permissions: ["repo.issues.write", "repo.issues.read"] },
    { level: "org", permissions: ["org.read", "repo.metadata.read"] },
  ] as never;
  assert.deepEqual(offered(roles, "repo"), ["repo.fork", "repo.issues.read", "repo.issues.write"]);
  assert.deepEqual(offered(roles, "org"), ["org.read"]);
  assert.deepEqual(grouped(["repo.fork", "repo.issues.read", "repo.issues.write"]), [["general", ["repo.fork"]], ["issues", ["repo.issues.read", "repo.issues.write"]]]);
  assert.equal(permWords("repo.issues.write"), "issues: write");
  assert.equal(permWords("repo.fork"), "fork");
});
