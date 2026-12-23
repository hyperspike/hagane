import { test } from "node:test";
import assert from "node:assert/strict";
import { describe } from "./approvals.ts";
import type { Approval } from "@/api/types";

const a = (operation: string, method: string, path: string, body?: Record<string, unknown>) => ({ operation, method, path, body: body ?? null }) as Approval;

test("in words", () => {
  assert.deepEqual(describe(a("deleteBranch", "DELETE", "/api/v1/repos/acme/widgets/branches/feature%2Fy")), { what: "Delete the branch feature/y", where: "acme/widgets", href: "/acme/widgets/branches" });
  assert.deepEqual(describe(a("mergePull", "PUT", "/api/v1/repos/acme/widgets/pulls/7/merge", { merge_method: "squash" })), { what: "Merge pull request #7 (squash)", where: "acme/widgets", href: "/acme/widgets/pulls/7" });
  assert.equal(describe(a("renameBranch", "POST", "/api/v1/repos/acme/w/branches/old/rename", { new_name: "new" })).what, "Rename the branch old to new");
  assert.deepEqual(describe(a("createOrgRepository", "POST", "/api/v1/orgs/acme/repos", { name: "tool" })), { what: "Create the repository tool", where: "acme", href: "/acme" });
  assert.equal(describe(a("updateRepository", "PATCH", "/api/v1/repos/acme/w", { default_branch: "dev", archived: true })).what, "Change the repository's default branch, archived");
  assert.deepEqual(describe(a("somethingNew", "POST", "/api/v1/user/x?y=1")), { what: "POST /user/x", where: "" });
  const digest = "sha256:" + "ab".repeat(32);
  assert.deepEqual(describe(a("setPackageTag", "PUT", "/api/v1/repos/acme/widgets/packages/tags/v1.2.0?image=web%2Fapi", { digest })), {
    what: "Tag abababababab of acme/widgets/web/api as v1.2.0",
    where: "acme/widgets",
    href: `/acme/widgets/packages/versions/${encodeURIComponent(digest)}?image=web%2Fapi`,
  });
  assert.equal(describe(a("deletePackageVersion", "DELETE", `/api/v1/repos/acme/widgets/packages/versions/${digest}`)).what, "Delete the version abababababab of acme/widgets");
});
