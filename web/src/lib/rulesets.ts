// Rulesets as a form: which rules, their parameters, which refs and repos,
// who bypasses; to and from the API's shape, and a one-line summary.
import type { BypassActor, CreateRuleset, Ruleset, RulesetRule } from "@/api/types";
import type { components } from "@/api/schema";

type RequiredWorkflow = components["schemas"]["RequiredWorkflow"];

type RuleType = RulesetRule["type"];
export const RULES: { type: RuleType; label: string; help: string }[] = [
  { type: "pull_request", label: "Require a pull request", help: "Branches move only by merging a pull request, which must meet the settings below." },
  { type: "required_status_checks", label: "Require status checks", help: "A pull request merges only once the named checks pass on its head." },
  { type: "merge_queue", label: "Require the merge queue", help: "Pull requests merge through the branch's queue, tested together." },
  { type: "required_linear_history", label: "Require linear history", help: "No merge commits: pull requests merge by squash or rebase." },
  { type: "required_signatures", label: "Require signed commits", help: "Every commit has a verified signature." },
  { type: "non_fast_forward", label: "Block force pushes", help: "Nobody may rewrite a matching ref's history." },
  { type: "deletion", label: "Block deletion", help: "Nobody may delete a matching ref." },
  { type: "creation", label: "Block creation", help: "Nobody may create a matching ref." },
  { type: "update", label: "Block updates", help: "Nobody may move a matching ref, merging included." },
  { type: "agents", label: "Keep agents out", help: "Agents may not create, update or delete a matching ref." },
  { type: "required_workflows", label: "Require workflows", help: "Pinned workflows, from any repository in the enterprise, run on every push and pull request here, and must pass to merge." },
  { type: "workflow_policy", label: "Actions policy", help: "Which runs wait for approval, and what agents' runs may do. It blocks no push." },
];
/** What an agent run's job token may be given write on. */
export const AGENT_PERMS = ["actions", "checks", "contents", "issues", "pull-requests", "statuses"] as const;
export const ruleLabel = (t: string) => RULES.find((r) => r.type === t)?.label ?? t;

export interface RulesetForm {
  name: string;
  target: "branch" | "tag";
  enforcement: "active" | "evaluate" | "disabled";
  refInclude: string;
  refExclude: string;
  repoInclude: string;
  repoExclude: string;
  /** Kept as loaded: the editor doesn't change property conditions. */
  repoProperty: Ruleset["conditions"]["repository_property"] | undefined;
  rules: Record<RuleType, boolean>;
  approvals: number;
  dismissStale: boolean;
  codeOwners: boolean;
  threads: boolean;
  checks: string;
  strict: boolean;
  queueMethod: "merge" | "squash" | "rebase";
  queueBatch: number;
  queueTimeout: number;
  forkApproval: "all_untrusted" | "first_time";
  agentApproval: "never" | "paths" | "always";
  agentPaths: string;
  agentOidc: boolean;
  agentWrite: string[];
  required: RequiredWorkflow[];
  bypass: BypassActor[];
}

// A pinned ref: a full sha as it is, a tag as refs/tags/NAME (a bare name is taken as a tag's).
export const refOf = (s: string) => {
  const t = s.trim();
  return /^[0-9a-f]{40}([0-9a-f]{24})?$/.test(t) || t.startsWith("refs/") ? t : t ? `refs/tags/${t}` : "";
};
const lines = (s: string) => s.split(/[\n,]/).map((x) => x.trim()).filter(Boolean);
const join = (a: readonly string[] | undefined) => (a ?? []).join("\n");

export function blankForm(org: boolean): RulesetForm {
  return {
    name: "",
    target: "branch",
    enforcement: "active",
    refInclude: "~DEFAULT_BRANCH",
    refExclude: "",
    repoInclude: org ? "*" : "",
    repoExclude: "",
    repoProperty: undefined,
    rules: Object.fromEntries(RULES.map((r) => [r.type, false])) as Record<RuleType, boolean>,
    approvals: 1,
    dismissStale: false,
    codeOwners: false,
    threads: false,
    checks: "",
    strict: false,
    queueMethod: "merge",
    queueBatch: 5,
    queueTimeout: 60,
    forkApproval: "all_untrusted",
    agentApproval: "never",
    agentPaths: "",
    agentOidc: false,
    agentWrite: [],
    required: [{ repository: "", path: ".github/workflows/", ref: "" }],
    bypass: [],
  };
}

export function toForm(r: Ruleset): RulesetForm {
  const f = blankForm(false);
  const param = (t: RuleType) => r.rules.find((x) => x.type === t)?.parameters ?? {};
  const pr = param("pull_request"), sc = param("required_status_checks"), mq = param("merge_queue"), wp = param("workflow_policy"), rw = param("required_workflows");
  return {
    ...f,
    name: r.name,
    target: r.target,
    enforcement: r.enforcement,
    refInclude: join(r.conditions.ref_name.include),
    refExclude: join(r.conditions.ref_name.exclude),
    repoInclude: join(r.conditions.repository_name?.include),
    repoExclude: join(r.conditions.repository_name?.exclude),
    repoProperty: r.conditions.repository_property,
    rules: { ...f.rules, ...Object.fromEntries(r.rules.map((x) => [x.type, true])) },
    approvals: pr.required_approving_review_count ?? 0,
    dismissStale: !!pr.dismiss_stale_reviews_on_push,
    codeOwners: !!pr.require_code_owner_review,
    threads: !!pr.required_review_thread_resolution,
    checks: join(sc.required_status_checks?.map((c) => c.context)),
    strict: !!sc.strict_required_status_checks_policy,
    queueMethod: (mq.merge_method as RulesetForm["queueMethod"]) ?? "merge",
    queueBatch: mq.max_entries_to_build ?? 5,
    queueTimeout: mq.check_response_timeout_minutes ?? 60,
    forkApproval: wp.fork_approval ?? "all_untrusted",
    agentApproval: wp.agent_approval ?? "never",
    agentPaths: join(wp.agent_approval_paths),
    agentOidc: !!wp.agent_oidc,
    agentWrite: Object.entries(wp.agent_token_permissions ?? {}).filter(([, v]) => v === "write").map(([k]) => k),
    required: rw.workflows?.length ? rw.workflows.map((w) => ({ ...w })) : f.required,
    bypass: r.bypass_actors.map((b) => ({ ...b })),
  };
}

export function fromForm(f: RulesetForm, org: boolean): CreateRuleset {
  const refEx = lines(f.refExclude), repoIn = lines(f.repoInclude), repoEx = lines(f.repoExclude);
  const rules: RulesetRule[] = RULES.filter((r) => f.rules[r.type]).map((r): RulesetRule => {
    if (r.type === "pull_request")
      return {
        type: r.type,
        parameters: {
          required_approving_review_count: f.approvals,
          dismiss_stale_reviews_on_push: f.dismissStale,
          require_code_owner_review: f.codeOwners,
          required_review_thread_resolution: f.threads,
        },
      };
    if (r.type === "required_status_checks")
      return { type: r.type, parameters: { required_status_checks: lines(f.checks).map((context) => ({ context })), strict_required_status_checks_policy: f.strict } };
    if (r.type === "merge_queue")
      return { type: r.type, parameters: { merge_method: f.queueMethod, max_entries_to_build: f.queueBatch, check_response_timeout_minutes: f.queueTimeout } };
    if (r.type === "required_workflows")
      return {
        type: r.type,
        parameters: { workflows: f.required.filter((w) => w.repository.trim()).map((w) => ({ repository: w.repository.trim(), path: w.path.trim(), ref: refOf(w.ref) })) },
      };
    if (r.type === "workflow_policy")
      return {
        type: r.type,
        parameters: {
          fork_approval: f.forkApproval,
          agent_approval: f.agentApproval,
          ...(f.agentApproval === "paths" ? { agent_approval_paths: lines(f.agentPaths) } : {}),
          agent_oidc: f.agentOidc,
          ...(f.agentWrite.length ? { agent_token_permissions: Object.fromEntries(f.agentWrite.map((k) => [k, "write" as const])) } : {}),
        },
      };
    return { type: r.type };
  });
  return {
    name: f.name.trim(),
    target: f.target,
    enforcement: f.enforcement,
    conditions: {
      ref_name: { include: lines(f.refInclude), ...(refEx.length ? { exclude: refEx } : {}) },
      ...(org && repoIn.length ? { repository_name: { include: repoIn, ...(repoEx.length ? { exclude: repoEx } : {}) } } : {}),
      ...(org && f.repoProperty ? { repository_property: f.repoProperty } : {}),
    },
    rules,
    bypass_actors: f.bypass.filter((b) => b.name.trim()).map((b) => ({ kind: b.kind, name: b.name.trim() })),
  };
}

/** "Require a pull request, Block force pushes · main, release/*". */
export function summary(r: Ruleset): string {
  const refs = r.conditions.ref_name.include.map((p) => (p === "~DEFAULT_BRANCH" ? "the default branch" : p === "~ALL" ? `every ${r.target}` : p)).join(", ");
  return `${r.rules.map((x) => ruleLabel(x.type)).join(", ")} · ${refs}`;
}
