// Rulesets as a form: which rules, their parameters, which refs and repos,
// who bypasses; to and from the API's shape, and a one-line summary.
import type { BypassActor, CreateRuleset, Ruleset, RulesetRule } from "@/api/types";
import type { components } from "@/api/schema";

type RequiredWorkflow = components["schemas"]["RequiredWorkflow"];
type EvidenceWriter = components["schemas"]["EvidenceWriter"];

type RuleType = RulesetRule["type"];

/** review_tier's graph thresholds: the figures at which a pull request is at least medium or high. */
export type TierLevel = "medium" | "high";
export type TierFigure = "dependents" | "dependent_files" | "communities";
export const TIER_FIGURES: { figure: TierFigure; label: string; max: number }[] = [
  { figure: "dependents", label: "Dependents", max: 100000 },
  { figure: "dependent_files", label: "Dependent files", max: 20 },
  { figure: "communities", label: "Communities", max: 1000 },
];
/** What applies when a rule leaves a threshold empty. */
export const TIER_DEFAULTS: Record<TierLevel, Record<TierFigure, number>> = {
  medium: { dependents: 1, dependent_files: 1, communities: 2 },
  high: { dependents: 25, dependent_files: 10, communities: 4 },
};
type Thresholds = Record<TierLevel, Record<TierFigure, number | "">>;
const blankThresholds = (): Thresholds => ({
  medium: { dependents: "", dependent_files: "", communities: "" },
  high: { dependents: "", dependent_files: "", communities: "" },
});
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
  {
    type: "required_evidence",
    label: "Require evidence",
    help: "A pull request merges only once each named piece of evidence is on its head, written by one of its writers from this repository, and signed where it says. It blocks no push.",
  },
  { type: "review_tier", label: "Review tiers", help: "A pull request gets a tier, low, medium or high, from the paths it changes and what the code graph says it reaches; higher tiers need more approvals to merge. It blocks no push." },
  { type: "max_file_size", label: "Limit file size", help: "No commit may add or change a file over the limit. Large files belong in LFS." },
  { type: "file_path_restriction", label: "Restrict paths", help: "No commit may change, add or delete a file at these paths." },
  { type: "file_extension_restriction", label: "Restrict file extensions", help: "No commit may add or change a file with these endings." },
  { type: "max_file_path_length", label: "Limit path length", help: "No commit may add a path longer than the limit." },
  { type: "commit_message_pattern", label: "Commit message pattern", help: "Every commit's message must pass the pattern." },
  { type: "commit_author_email_pattern", label: "Author email pattern", help: "Every commit's author email must pass the pattern." },
  { type: "committer_email_pattern", label: "Committer email pattern", help: "Every commit's committer email must pass the pattern." },
  {
    type: "workflow_lockfile",
    label: "Require workflow lockfile",
    help: "GitHub's Require lockfile: a workflow runs only if .github/workflows/actions.lock, which gh actions-lock writes, has it. It blocks no push.",
  },
  { type: "workflow_policy", label: "Actions policy", help: "Which agents' runs wait for approval. It blocks no push, and only tightens: what agents' runs may do is set in the org's Actions policy." },
];
/** The push rules that read a commit's metadata: each has a pattern. */
export const PATTERN_RULES = ["commit_message_pattern", "commit_author_email_pattern", "committer_email_pattern"] as const;
export type PatternRule = (typeof PATTERN_RULES)[number];
export type PatternOperator = "starts_with" | "ends_with" | "contains" | "regex";
export interface PatternForm {
  operator: PatternOperator;
  pattern: string;
  negate: boolean;
  name: string;
}
const blankPatterns = (): Record<PatternRule, PatternForm> =>
  Object.fromEntries(PATTERN_RULES.map((t) => [t, { operator: "starts_with", pattern: "", negate: false, name: "" }])) as Record<PatternRule, PatternForm>;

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
  lastPush: boolean;
  codeOwners: boolean;
  threads: boolean;
  checks: string;
  strict: boolean;
  queueMethod: "merge" | "squash" | "rebase";
  queueBatch: number;
  queueTimeout: number;
  agentApproval: "never" | "paths" | "tier" | "always";
  agentPaths: string;
  /** workflow_lockfile: globs, one a line, of the workflows it requires the lockfile for; empty is every workflow. */
  lockfileWorkflows: string;
  /** review_tier: globs, one a line, that make a pull request at least medium or high. */
  tierMedium: string;
  tierHigh: string;
  tierApprovalsMedium: number;
  tierApprovalsHigh: number;
  /** review_tier: the graph's thresholds; empty is the default's. */
  tierThresholds: Thresholds;
  required: RequiredWorkflow[];
  /** required_evidence: each piece by name, its writers one a line (kind:name), and whether it must be signed. */
  evidence: EvidenceForm[];
  /** The push rules'. */
  maxFileSize: number;
  restrictedPaths: string;
  restrictedExtensions: string;
  maxPathLength: number;
  patterns: Record<PatternRule, PatternForm>;
  bypass: BypassActor[];
}

/** A piece of evidence a required_evidence rule needs, as the form has it. */
export interface EvidenceForm {
  name: string;
  /** One a line, or comma-separated: user:login, team:slug, bot:login or agent:login; a bare login is a user. */
  writers: string;
  signed: boolean;
}
const WRITER_KINDS = ["user", "team", "bot", "agent"] as const;

/** "agent:reviewer\nteam:qa" as the API's writers. */
export function parseWriters(s: string): EvidenceWriter[] {
  return lines(s).map((w) => {
    const i = w.indexOf(":");
    const kind = w.slice(0, i).trim().toLowerCase();
    return i > 0 && (WRITER_KINDS as readonly string[]).includes(kind)
      ? { kind: kind as EvidenceWriter["kind"], name: w.slice(i + 1).trim() }
      : { kind: "user", name: w.replace(/^@/, "") };
  });
}

/** The API's writers as the form's text. */
export const writersText = (ws: readonly EvidenceWriter[] | undefined) => (ws ?? []).map((w) => `${w.kind}:${w.name}`).join("\n");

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
    lastPush: false,
    codeOwners: false,
    threads: false,
    checks: "",
    strict: false,
    queueMethod: "merge",
    queueBatch: 5,
    queueTimeout: 60,
    agentApproval: "never",
    agentPaths: "",
    lockfileWorkflows: "",
    tierMedium: "",
    tierHigh: "",
    tierApprovalsMedium: 1,
    tierApprovalsHigh: 2,
    tierThresholds: blankThresholds(),
    required: [{ repository: "", path: ".github/workflows/", ref: "" }],
    evidence: [{ name: "", writers: "", signed: false }],
    maxFileSize: 100,
    restrictedPaths: "",
    restrictedExtensions: "",
    maxPathLength: 255,
    patterns: blankPatterns(),
    bypass: [],
  };
}

export function toForm(r: Ruleset): RulesetForm {
  const f = blankForm(false);
  const param = (t: RuleType) => r.rules.find((x) => x.type === t)?.parameters ?? {};
  const pr = param("pull_request"), sc = param("required_status_checks"), mq = param("merge_queue"), wp = param("workflow_policy"), rw = param("required_workflows"), rt = param("review_tier");
  const tierPaths = (t: "medium" | "high") => (rt.tier_paths ?? []).filter((x) => x.tier === t).flatMap((x) => x.paths).join("\n");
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
    lastPush: !!pr.require_last_push_approval,
    codeOwners: !!pr.require_code_owner_review,
    threads: !!pr.required_review_thread_resolution,
    checks: join(sc.required_status_checks?.map((c) => c.context)),
    strict: !!sc.strict_required_status_checks_policy,
    queueMethod: (mq.merge_method as RulesetForm["queueMethod"]) ?? "merge",
    queueBatch: mq.max_entries_to_build ?? 5,
    queueTimeout: mq.check_response_timeout_minutes ?? 60,
    agentApproval: wp.agent_approval ?? "never",
    agentPaths: join(wp.agent_approval_paths),
    lockfileWorkflows: join(param("workflow_lockfile").lockfile_workflows),
    tierMedium: tierPaths("medium"),
    tierHigh: tierPaths("high"),
    tierApprovalsMedium: rt.tier_approvals?.medium ?? (r.rules.some((x) => x.type === "review_tier") ? 0 : f.tierApprovalsMedium),
    tierApprovalsHigh: rt.tier_approvals?.high ?? (r.rules.some((x) => x.type === "review_tier") ? 0 : f.tierApprovalsHigh),
    tierThresholds: {
      medium: { ...f.tierThresholds.medium, ...rt.tier_thresholds?.medium },
      high: { ...f.tierThresholds.high, ...rt.tier_thresholds?.high },
    },
    required: rw.workflows?.length ? rw.workflows.map((w) => ({ ...w })) : f.required,
    evidence: param("required_evidence").required_evidence?.map((e) => ({ name: e.name, writers: writersText(e.writers), signed: !!e.signed })) ?? f.evidence,
    maxFileSize: param("max_file_size").max_file_size ?? f.maxFileSize,
    restrictedPaths: join(param("file_path_restriction").restricted_file_paths),
    restrictedExtensions: join(param("file_extension_restriction").restricted_file_extensions),
    maxPathLength: param("max_file_path_length").max_file_path_length ?? f.maxPathLength,
    patterns: Object.fromEntries(
      PATTERN_RULES.map((t) => {
        const p = param(t);
        return [t, { operator: p.operator ?? "starts_with", pattern: p.pattern ?? "", negate: !!p.negate, name: p.name ?? "" }];
      }),
    ) as Record<PatternRule, PatternForm>,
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
          require_last_push_approval: f.lastPush,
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
    if (r.type === "required_evidence")
      return {
        type: r.type,
        parameters: {
          required_evidence: f.evidence
            .filter((e) => e.name.trim())
            .map((e) => ({ name: e.name.trim(), writers: parseWriters(e.writers), ...(e.signed ? { signed: true } : {}) })),
        },
      };
    if (r.type === "workflow_lockfile") {
      const ws = lines(f.lockfileWorkflows);
      return ws.length ? { type: r.type, parameters: { lockfile_workflows: ws } } : { type: r.type };
    }
    if (r.type === "workflow_policy")
      return {
        type: r.type,
        parameters: {
          agent_approval: f.agentApproval,
          ...(f.agentApproval === "paths" ? { agent_approval_paths: lines(f.agentPaths) } : {}),
        },
      };
    if (r.type === "review_tier") {
      const medium = lines(f.tierMedium), high = lines(f.tierHigh);
      const set = (t: TierLevel) => Object.fromEntries(TIER_FIGURES.flatMap(({ figure }) => (f.tierThresholds[t][figure] === "" ? [] : [[figure, Number(f.tierThresholds[t][figure])]])));
      const thresholds = Object.fromEntries((["medium", "high"] as const).flatMap((t) => (Object.keys(set(t)).length ? [[t, set(t)]] : [])));
      return {
        type: r.type,
        parameters: {
          ...(medium.length || high.length
            ? {
                tier_paths: [
                  ...(high.length ? [{ tier: "high" as const, paths: high }] : []),
                  ...(medium.length ? [{ tier: "medium" as const, paths: medium }] : []),
                ],
              }
            : {}),
          tier_approvals: { medium: f.tierApprovalsMedium, high: f.tierApprovalsHigh },
          ...(Object.keys(thresholds).length ? { tier_thresholds: thresholds } : {}),
        },
      };
    }
    if (r.type === "max_file_size") return { type: r.type, parameters: { max_file_size: f.maxFileSize } };
    if (r.type === "max_file_path_length") return { type: r.type, parameters: { max_file_path_length: f.maxPathLength } };
    if (r.type === "file_path_restriction") return { type: r.type, parameters: { restricted_file_paths: lines(f.restrictedPaths) } };
    if (r.type === "file_extension_restriction") return { type: r.type, parameters: { restricted_file_extensions: lines(f.restrictedExtensions) } };
    if ((PATTERN_RULES as readonly string[]).includes(r.type)) {
      const p = f.patterns[r.type as PatternRule];
      return {
        type: r.type,
        parameters: { operator: p.operator, pattern: p.pattern, ...(p.negate ? { negate: true } : {}), ...(p.name.trim() ? { name: p.name.trim() } : {}) },
      };
    }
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
