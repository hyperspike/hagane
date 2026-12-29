import { test } from "node:test";
import assert from "node:assert/strict";
import { TIER_DEFAULTS, blankForm, fromForm, parseWriters, summary, toForm } from "./rulesets.ts";
import type { Ruleset } from "@/api/types";

const rs = {
  id: "1", name: "Protect", level: "org", source: "acme", target: "branch", enforcement: "evaluate",
  conditions: { ref_name: { include: ["~DEFAULT_BRANCH", "release/*"], exclude: ["release/old"] }, repository_name: { include: ["*"] }, repository_property: { include: [{ name: "tier", values: ["1"] }] } },
  rules: [
    { type: "pull_request", parameters: { required_approving_review_count: 2, dismiss_stale_reviews_on_push: true, require_last_push_approval: true } },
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
  assert.equal(out.rules[0]!.parameters!.require_last_push_approval, true);
  assert.equal(fromForm({ ...toForm(rs), lastPush: false }, true).rules[0]!.parameters!.require_last_push_approval, false);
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

test("workflow policy: round trip; paths only with paths; the removed fields dropped", () => {
  const p = {
    ...rs,
    rules: [{ type: "workflow_policy", parameters: { fork_approval: "first_time", agent_approval: "paths", agent_approval_paths: ["deploy/**", ".github/**"], agent_oidc: true, agent_token_permissions: { contents: "write" } } }],
  } as unknown as Ruleset;
  const f = toForm(p);
  assert.equal(f.agentApproval, "paths");
  assert.equal(f.agentPaths, "deploy/**\n.github/**");
  assert.deepEqual(fromForm(f, true).rules, [{ type: "workflow_policy", parameters: { agent_approval: "paths", agent_approval_paths: ["deploy/**", ".github/**"] } }]);
  assert.deepEqual(fromForm({ ...f, agentApproval: "always" }, true).rules, [{ type: "workflow_policy", parameters: { agent_approval: "always" } }]);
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

test("review tiers: paths by tier and approvals, both ways", () => {
  const r = {
    id: "x", name: "tiers", target: "branch", enforcement: "active", source: { kind: "repo", name: "a/b" },
    conditions: { ref_name: { include: ["~DEFAULT_BRANCH"] } }, bypass_actors: [],
    rules: [{ type: "review_tier", parameters: { tier_paths: [{ tier: "medium", paths: ["web/**"] }, { tier: "high", paths: ["internal/auth/**", "go.mod"] }, { tier: "medium", paths: ["docs/*.md"] }], tier_approvals: { high: 2 } } }],
  } as unknown as Ruleset;
  const f = toForm(r);
  assert.equal(f.tierMedium, "web/**\ndocs/*.md");
  assert.equal(f.tierHigh, "internal/auth/**\ngo.mod");
  assert.equal(f.tierApprovalsMedium, 0);
  assert.equal(f.tierApprovalsHigh, 2);
  assert.deepEqual(fromForm(f, false).rules, [
    { type: "review_tier", parameters: { tier_paths: [{ tier: "high", paths: ["internal/auth/**", "go.mod"] }, { tier: "medium", paths: ["web/**", "docs/*.md"] }], tier_approvals: { medium: 0, high: 2 } } },
  ]);
  assert.deepEqual(fromForm({ ...f, tierMedium: "", tierHigh: " " }, false).rules, [{ type: "review_tier", parameters: { tier_approvals: { medium: 0, high: 2 } } }]);
});

test("review tiers: the graph's thresholds, empty when the default's", () => {
  const r = {
    id: "x", name: "tiers", target: "branch", enforcement: "active", source: { kind: "repo", name: "a/b" },
    conditions: { ref_name: { include: ["~DEFAULT_BRANCH"] } }, bypass_actors: [],
    rules: [{ type: "review_tier", parameters: { tier_approvals: { high: 2 }, tier_thresholds: { high: { dependents: 10 } } } }],
  } as unknown as Ruleset;
  const f = toForm(r);
  assert.deepEqual(f.tierThresholds, { medium: { dependents: "", dependent_files: "", communities: "" }, high: { dependents: 10, dependent_files: "", communities: "" } });
  assert.deepEqual(fromForm(f, false).rules, [{ type: "review_tier", parameters: { tier_approvals: { medium: 0, high: 2 }, tier_thresholds: { high: { dependents: 10 } } } }]);
  f.tierThresholds.medium.communities = 3;
  f.tierThresholds.high.dependents = "";
  assert.deepEqual(fromForm(f, false).rules, [{ type: "review_tier", parameters: { tier_approvals: { medium: 0, high: 2 }, tier_thresholds: { medium: { communities: 3 } } } }]);
  assert.deepEqual(blankForm(false).tierThresholds.high, { dependents: "", dependent_files: "", communities: "" });
  assert.equal(TIER_DEFAULTS.high.dependents, 25);
});

test("push rules: round trip, each with its own parameters", () => {
  const p = {
    ...rs,
    rules: [
      { type: "max_file_size", parameters: { max_file_size: 50 } },
      { type: "file_path_restriction", parameters: { restricted_file_paths: ["secrets/**", "*.pem"] } },
      { type: "file_extension_restriction", parameters: { restricted_file_extensions: [".exe"] } },
      { type: "commit_message_pattern", parameters: { operator: "regex", pattern: "^[A-Z]+-\\d+ ", name: "A ticket first" } },
      { type: "committer_email_pattern", parameters: { operator: "ends_with", pattern: "@bots.example", negate: true } },
    ],
  } as Ruleset;
  assert.deepEqual(fromForm(toForm(p), true).rules, p.rules);
});

test("workflow lockfile: round trip; no workflows is every workflow", () => {
  const p = { ...rs, rules: [{ type: "workflow_lockfile", parameters: { lockfile_workflows: [".github/workflows/release.yml", "deploy/**"] } }] } as unknown as Ruleset;
  const f = toForm(p);
  assert.equal(f.lockfileWorkflows, ".github/workflows/release.yml\ndeploy/**");
  assert.deepEqual(fromForm(f, true).rules, [{ type: "workflow_lockfile", parameters: { lockfile_workflows: [".github/workflows/release.yml", "deploy/**"] } }]);
  assert.deepEqual(fromForm({ ...f, lockfileWorkflows: " \n" }, true).rules, [{ type: "workflow_lockfile" }]);
  assert.equal(summary({ ...p, conditions: { ref_name: { include: ["~ALL"] } } } as Ruleset), "Require workflow lockfile · every branch");
});

test("required evidence: round trip, writers as kind:name lines, blank pieces dropped", () => {
  const r = {
    ...rs,
    rules: [
      {
        type: "required_evidence",
        parameters: {
          required_evidence: [
            { name: "Agent review", writers: [{ kind: "agent", name: "reviewer" }], signed: true },
            { name: "Test plan", writers: [{ kind: "user", name: "bob" }, { kind: "team", name: "qa" }] },
          ],
        },
      },
    ],
  } as Ruleset;
  const f = toForm(r);
  assert.equal(f.evidence[1]!.writers, "user:bob\nteam:qa");
  f.evidence.push({ name: " ", writers: "", signed: false });
  const out = fromForm(f, true);
  assert.deepEqual(out.rules[0]!.parameters!.required_evidence, [
    { name: "Agent review", writers: [{ kind: "agent", name: "reviewer" }], signed: true },
    { name: "Test plan", writers: [{ kind: "user", name: "bob" }, { kind: "team", name: "qa" }] },
  ]);
  assert.deepEqual(parseWriters("@carol, Bot:ci\nteam:core\nnobody:x"), [
    { kind: "user", name: "carol" },
    { kind: "bot", name: "ci" },
    { kind: "team", name: "core" },
    { kind: "user", name: "nobody:x" },
  ]);
  assert.equal(summary(r).startsWith("Require evidence"), true);
});
