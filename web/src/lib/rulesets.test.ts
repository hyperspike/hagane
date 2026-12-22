import { test } from "node:test";
import assert from "node:assert/strict";
import { blankForm, fromForm, summary, toForm } from "./rulesets.ts";
import type { Ruleset } from "@/api/types";

const rs = {
  id: "1", name: "Protect", level: "org", source: "acme", target: "branch", enforcement: "evaluate",
  conditions: { ref_name: { include: ["~DEFAULT_BRANCH", "release/*"], exclude: ["release/old"] }, repository_name: { include: ["*"] }, repository_property: { include: [{ name: "tier", values: ["1"] }] } },
  rules: [
    { type: "pull_request", parameters: { required_approving_review_count: 2, dismiss_stale_reviews_on_push: true } },
    { type: "required_status_checks", parameters: { required_status_checks: [{ context: "ci/build" }, { context: "ci/test" }], strict_required_status_checks_policy: true } },
    { type: "non_fast_forward" },
  ],
  bypass_actors: [{ kind: "team", name: "release" }],
  created_at: "", updated_at: "",
} as Ruleset;

test("round trip, property condition kept", () => {
  const out = fromForm(toForm(rs), true);
  assert.deepEqual(out.conditions, rs.conditions);
  assert.deepEqual(out.rules.map((r) => r.type), ["pull_request", "required_status_checks", "non_fast_forward"]);
  assert.equal(out.rules[0]!.parameters!.required_approving_review_count, 2);
  assert.deepEqual(out.rules[1]!.parameters!.required_status_checks, [{ context: "ci/build" }, { context: "ci/test" }]);
  assert.equal(out.enforcement, "evaluate");
  assert.deepEqual(out.bypass_actors, [{ kind: "team", name: "release" }]);
});
test("a repo's ruleset names no repositories; blank bypass rows go", () => {
  const f = { ...blankForm(false), name: " Main ", rules: { ...blankForm(false).rules, deletion: true }, bypass: [{ kind: "user" as const, name: " " }] };
  const out = fromForm(f, false);
  assert.deepEqual(out, { name: "Main", target: "branch", enforcement: "active", conditions: { ref_name: { include: ["~DEFAULT_BRANCH"] } }, rules: [{ type: "deletion" }], bypass_actors: [] });
});
test("summary", () => {
  assert.equal(summary(rs), "Require a pull request, Require status checks, Block force pushes · the default branch, release/*");
});

test("workflow policy: round trip; paths only with paths; write keys only", () => {
  const p = {
    ...rs,
    rules: [{ type: "workflow_policy", parameters: { fork_approval: "first_time", agent_approval: "paths", agent_approval_paths: ["deploy/**", ".github/**"], agent_oidc: true, agent_token_permissions: { contents: "write", issues: "read" } } }],
  } as unknown as Ruleset;
  const f = toForm(p);
  assert.equal(f.forkApproval, "first_time");
  assert.equal(f.agentPaths, "deploy/**\n.github/**");
  assert.deepEqual(f.agentWrite, ["contents"]);
  assert.deepEqual(fromForm(f, true).rules, [
    { type: "workflow_policy", parameters: { fork_approval: "first_time", agent_approval: "paths", agent_approval_paths: ["deploy/**", ".github/**"], agent_oidc: true, agent_token_permissions: { contents: "write" } } },
  ]);
  const g = { ...f, agentApproval: "always" as const, agentWrite: [] };
  assert.deepEqual(fromForm(g, true).rules, [{ type: "workflow_policy", parameters: { fork_approval: "first_time", agent_approval: "always", agent_oidc: true } }]);
});

test("required workflows: round trip, blank rows dropped, a bare tag name pinned as a tag", () => {
  const sha = "a".repeat(40);
  const p = { ...rs, rules: [{ type: "required_workflows", parameters: { workflows: [{ repository: "acme/handbook", path: ".github/workflows/scan.yml", ref: sha }] } }] } as unknown as Ruleset;
  const f = toForm(p);
  assert.deepEqual(f.required, [{ repository: "acme/handbook", path: ".github/workflows/scan.yml", ref: sha }]);
  f.required.push({ repository: " acme/tools ", path: ".forgejo/workflows/lint.yaml", ref: "v1.2" }, { repository: "", path: ".github/workflows/", ref: "" });
  assert.deepEqual(fromForm(f, true).rules, [
    {
      type: "required_workflows",
      parameters: {
        workflows: [
          { repository: "acme/handbook", path: ".github/workflows/scan.yml", ref: sha },
          { repository: "acme/tools", path: ".forgejo/workflows/lint.yaml", ref: "refs/tags/v1.2" },
        ],
      },
    },
  ]);
  assert.equal(blankForm(true).required.length, 1);
});
