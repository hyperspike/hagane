# Licence compliance

The roadmap's "Licence compliance" (M). This is about the licences of a repository's **dependencies**, not Hagane's own licence keys (`shipping.md`). Hagane already knows them: the code graph turns manifests and lockfiles into dependency nodes, and the reference worker reads the licence each fetched version declares (`sbom.md` §7, codeboard 00072). The SBOM lists them; nothing judged them. This adds a policy, a report, a check on pull requests and a ruleset rule that makes it block.

## What it does

- **A policy** for the enterprise and one for each org (00348, `licence_policies`). Each has rules that allow, flag for review or deny a licence by SPDX id, id `WITH` exception or whole expression; an action for known licences no rule names (`unlisted`); an action for versions whose licence isn't known (`unknown`); dependencies it doesn't check (`ignored`, as `ecosystem:name`); and whether it skips dependencies only for development or the build.
- **Evaluation** (`internal/licences`, no database): every policy that applies to a repo does, its enterprise's and its org's, and the most restrictive wins, as with rulesets.
- **A branch's report**: `getGraphLicences` (JSON, ETag) and `exportGraphLicences` (CSV or JSON attachment). One row per dependency version: its licence, the decision, the rule and policy that made it, and where it came from (the manifests that declare it, or the chain of dependencies that brings it in).
- **A pull request's changes**: `getPullLicences`, the dependency versions its head's graph has and its base's doesn't, where the dependency is new or its licence differs. The merge box shows them.
- **Blocking**: a ruleset rule, `licence_compliance`, at any layer. Where it applies to the base, a denied licence the pull request brings in is a merge blocker (`licences`), as is a head whose graph isn't yet of its head commit. Evaluate mode and bypass actors work as for every rule.
- **Audit**: `licence.policy.set` and `licence.policy.deleted`, with the policy before and after.
- **SPA**: org settings and enterprise settings › Licence policy (the org page shows the enterprise's beside its own); the Graph tab's Licences page, with filters and the two downloads; a row in the merge box.

## Evaluating an expression

A dependency version's licence is an SPDX expression as the reference worker stored it (validated there, deprecated ids mapped). For each policy that checks the dependency:

1. A rule naming the whole expression (or any sub-expression), matched by a canonical key (lower case, operands of `AND`/`OR` sorted), decides that node for that policy.
2. Otherwise an id is decided by its rule, else by `unlisted`. `X WITH E` is decided by a rule for the pair, else as `X`: an exception only loosens.
3. `AND` takes the most restrictive of its parts; `OR` the least, so an `OR` is satisfied when any branch is allowed.

Policies are combined at the leaves, not at the top: for `MIT OR ISC`, where the enterprise allows only ISC and the org only MIT, the answer is deny, because no single choice satisfies both. Policies with a rule for a node judge it by that rule; the others judge it by its parts, together. A version with no known licence (not fetched, or not plain SPDX) takes the most restrictive `unknown`.

Each policy's `ignored` and `skip_development` exempt the dependency from that policy alone: an org can't exempt what its enterprise checks. Dependencies only BOMs and parent POMs name (SBOM scope `excluded`) ship no code and are never checked.

## Pull requests

- The base is the base branch's graph, as built; the head is the head branch's graph, the fork's for a cross-repo pull request (read as the caller reads that repo). Hagane builds every pushed branch's graph, so the check waits for it.
- A change is a head version the base doesn't have, of a dependency the base lacks (`added`) or whose licence isn't among the base's versions' licences (`changed`). A version bump under the same licence is no change.
- State is `checked` only when the head's graph is of the pull request's head commit; otherwise `building`, `stale`, `failed` or `no_graph`, and the merge blocker says "aren't checked yet". With no policy at all, nothing is denied and nothing waits.
- The blocker lists at most five denied dependencies by name, version and licence. Licences for review are shown, never blocking.

## Decisions taken

These are the choices made where Dan might decide otherwise.

1. **Blocking is a ruleset rule, not a policy switch.** The policy says what is denied; `licence_compliance` says where that blocks. It gets rulesets' targeting (refs, repos, properties), evaluate mode, bypass actors and three layers for free, and works like `review_tier`, which also reads the graph at merge time. The alternative, a per-rule "block" flag in the policy, would have needed its own targeting and bypass. No commit status or check run is written: blockers are computed when the pull request is read, as review tiers are, so nothing goes stale.
2. **Only what the pull request brings in blocks.** A violation already on the base doesn't block unrelated pull requests; the branch report shows it. A version bump under the same licence isn't a change, even if that licence is now denied.
3. **Fail closed while the head's graph isn't of its head.** With a rule and a policy, a pull request waits for its head's graph; a repo whose graphs never build (graphs off, or a fork's graph that can't be read) can't merge into a branch the rule covers. With no policy that applies, nothing waits.
4. **Most restrictive wins, combined per licence id.** Same as rulesets: an org can't allow what its enterprise denies, and its exemptions are its own. Org and enterprise only; no repo-level policy (a repo's rulesets choose where it blocks, not what is allowed).
5. **Three actions, one meaning each.** `allow`, `review` (flagged, never blocks), `deny` (blocks where the rule applies). `unlisted` defaults to allow and `unknown` to allow, so a new policy with only deny rules behaves as a denylist; an allowlist sets `unlisted: deny`.
6. **Unknown licences are their own setting.** Hagane knows a licence only for versions the reference worker has fetched (`fetch_dependencies`), so in a repo that doesn't fetch, every version is unknown. Making `unknown` default to allow keeps a fresh policy from blocking everything there; an org that wants certainty sets it to review or deny.
7. **Permissions are the rulesets'.** Reading a policy needs `org.rulesets.read` / `enterprise.rulesets.read`, writing it `…rulesets.write`; RLS reuses `hagane_ruleset_writable`. No new permission, so no role migration. The rows are visible in the tenant, as rulesets are, because a repo's readers are told which rule a dependency broke (its licence and note).
8. **The report is for those who read the code** (`repo.contents.read`), as the SBOM is, anonymous readers of a public repo included. They see the decisions, the rules' notes and which policies apply (the org's login and the enterprise's slug), not the whole policy.
9. **A policy is replaced whole** (`PUT`), at most 500 rules and 500 exemptions; rules naming the same licence (by canonical key) are refused. Rule licences are any SPDX-shaped id, not only those the reference worker recognises, so `LicenseRef-…` and ids it doesn't know yet can be named.
10. **CSV cells that a spreadsheet would read as a formula** (`= + - @`, tab, CR) are prefixed with `'`. npm's scoped names (`@scope/pkg`) are among them.
11. **"Where it came from"** is the manifests that declare a direct dependency, and for a transitive one the shortest chain from a direct dependency through the lockfile's edges. The graph knows edges per dependency, not per version, so the chain can over-state, as the SBOM's graph does.

## Not done

- **The org export (#12)** doesn't carry licence policies yet: its E3/E4 work is on another branch, and its readers are SECURITY DEFINER functions of their own.
- **Webhooks** for policy changes, and a notification when a branch's report gains a denied licence.
- **Concluded licences** (reading LICENSE files of npm or Cargo packages, as for Go) and per-package overrides of a licence Hagane has wrong: a policy can only `ignore` such a dependency.
- **Container images**: their SBOMs are the build tool's (`sbom.md` §8).
- **Caching** the pull request's evaluation: each read of a pull request with the rule reads both branches' dependency lists.

## Where it lives

- `internal/licences`: SPDX expressions, policies and decisions.
- `internal/store/migrations/00348_licence_policies.sql`, `internal/store/queries/licence_policies.sql`.
- `internal/rules`: `LicenceCompliance`, `LicenceRules`.
- `internal/server/licences.go`: the policy operations, the report and export, the pull request's changes and the merge blocker (`mergeBlockers` in `required.go` calls it).
- `internal/sbom`, `internal/codeboard/codegraph/sbom.go`: each dependency's manifests and its scope.
- `spec/components/licences.yaml`, `spec/paths/{org,enterprise}-licence-policy.yaml`, `graph-licences*.yaml`, `repo-pull-licences.yaml`.
- `web/src/components/licences/LicencePolicyEditor.vue`, `pages/org/OrgLicencePolicy.vue`, `pages/enterprise/EnterpriseLicencePolicy.vue`, `pages/GraphLicencesPage.vue`, `components/pulls/PullLicences.vue`.
