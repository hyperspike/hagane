<script setup lang="ts">
// The box above the composer: where the pull request stands (draft, review
// decision, behind its base, conflicts) and, for those who may, merging
// and updating the branch. Merge sends the head commit shown, so a push
// since then is refused (409 head_moved) rather than merged unseen.
import { headLabel } from "@/lib/pulls";
import { computed, ref, watch } from "vue";
import { api } from "@/api/client";
import type { MergeMethod, Pull } from "@/api/types";
import Byline from "@/components/Byline.vue";
import Icon from "@/components/Icon.vue";
import RelTime from "@/components/RelTime.vue";
import { shortSha } from "@/lib/format";
import { commitLink, conflictsLink, pullLink, queueLink, type RepoRef } from "@/lib/links";
import { evidenceHash, MISSING_WORDS, missingEvidence } from "@/lib/evidence";
import { useRepo } from "@/lib/repo";
import { call, useLoad } from "@/lib/load";
import { plural } from "@/lib/format";
import ChecksList from "@/components/checks/ChecksList.vue";
import PullLicences from "@/components/pulls/PullLicences.vue";
import OverrideStart from "@/components/overrides/OverrideStart.vue";
import { stateClass, stateIcon, summary, useStatus } from "@/lib/statuses";

const props = defineProps<{ pull: Pull; repo: RepoRef; busy: boolean }>();
const emit = defineEmits<{
  merge: [body: { method: MergeMethod; sha: string; delete_branch: boolean; commit_title?: string }];
  update: [method: "merge" | "rebase"];
  draft: [draft: boolean];
  auto: [body: { method?: MergeMethod; commit_title?: string } | null];
  queue: [on: boolean];
  override: [];
}>();
const p = computed(() => props.pull);
// Resolving commits a merge to the head branch: not a fork's.
const { repo: repoInfo } = useRepo();
const canResolve = computed(() => p.value.issue.state === "open" && !p.value.head.cross_repo && !!repoInfo.data?.viewer_permissions?.includes("repo.pulls.merge"));
const method = ref<MergeMethod>("merge");
const title = ref("");
const del = ref(false);
const defaultTitle = computed(() =>
  method.value === "squash" ? `${p.value.issue.title} (#${p.value.number})` : `Merge pull request #${p.value.number} from ${headLabel(p.value)}`,
);
watch(defaultTitle, (t) => (title.value = t), { immediate: true });
const allMethods: { value: MergeMethod; label: string }[] = [
  { value: "merge", label: "Create a merge commit" },
  { value: "squash", label: "Squash and merge" },
  { value: "rebase", label: "Rebase and merge" },
  { value: "fast_forward", label: "Fast-forward" },
];
// A base that requires linear history refuses merge commits: offer the
// rest, starting with squash.
const baseRules = useLoad(
  () => `${props.repo.owner}/${props.repo.repo}@${p.value.base.ref}`,
  () => call(api.GET("/repos/{owner}/{repo}/rules", { params: { path: props.repo, query: { ref: p.value.base.ref } } })),
);
const signedOnly = computed(() => !!baseRules.data?.rules.some((r) => r.type === "required_signatures"));
const linear = computed(() => !!baseRules.data?.rules.some((r) => r.type === "required_linear_history"));
const methods = computed(() => (linear.value ? allMethods.filter((m) => m.value !== "merge") : allMethods));
watch(linear, (l) => l && method.value === "merge" && (method.value = "squash"), { immediate: true });
// The repo's approval rules that apply here, read again with the pull
// request: each shows its approvals, and a blocker of theirs shows there
// rather than in the list of what the rulesets need.
const pullRound = ref(0);
watch(() => props.pull, () => pullRound.value++);
const approvalRules = useLoad(
  () => `${props.repo.owner}/${props.repo.repo}#${p.value.number}@${pullRound.value}`,
  () => call(api.GET("/repos/{owner}/{repo}/pulls/{number}/approval-rules", { params: { path: { ...props.repo, number: p.value.number } } })),
);
const rulesetBlockers = computed(() =>
  (p.value.merge_blockers ?? []).filter((b) => (b.kind !== "approval_rule" || !approvalRules.data) && (b.kind !== "evidence" || !b.evidence?.length)),
);
// Required evidence (A4): each piece a required_evidence rule still needs,
// and why, linked to the piece (or the Evidence tab, when there's none).
const evidenceNeeded = computed(() => missingEvidence(p.value.merge_blockers ?? []));
const ruleWho = (r: { users: { login: string }[]; teams: { name: string }[] }) =>
  [...r.users.map((u) => `@${u.login}`), ...r.teams.map((t) => `${t.name} (team)`)].join(", ");
// The head's checks, read again whenever the page reloads the pull request.
const checks = useStatus(() => ({ repo: props.repo, sha: p.value.head.sha || undefined }));
watch(() => props.pull, () => checks.reload());
const showChecks = ref<boolean | null>(null);
const checksOpen = computed(() => showChecks.value ?? checks.data?.state !== "success");
const checksHead: Record<string, string> = { success: "All checks have passed", failure: "Some checks failed", error: "Some checks errored", pending: "Some checks haven't finished" };
// The merge queue: a base with one is merged into only through it, so
// those who may merge queue instead, by the queue rule's method. Being
// behind doesn't stop queueing (the queue tests on the base's tip);
// anything else the rules want does, and auto-merge then queues it once
// nothing does.
const queued = computed(() => p.value.merge_queue_entry);
const canQueue = computed(() => !!p.value.viewer_can.enqueue);
const holdsQueue = computed(
  () =>
    p.value.draft ||
    p.value.mergeable === false ||
    !p.value.head.sha ||
    !!p.value.merge_blockers?.some((b) => b.kind !== "behind" && !b.evaluate && !b.bypassed),
);
// A rule that blocks, and nobody's bypassing: where an emergency override
// may be started.
const ruleBlocks = computed(() => !!p.value.merge_blockers?.some((b) => b.kind !== "behind" && !b.evaluate && !b.bypassed));
const blocked = computed(() => p.value.draft || p.value.mergeable === false || !p.value.head.sha);
// Auto-merge: for when it can't merge yet (rules, checks); it merges as
// soon as nothing blocks. Turning it on takes the method and title chosen.
const auto = computed(() => p.value.auto_merge);
const canAuto = computed(() => !!p.value.viewer_can.auto_merge);
const waiting = computed(() => !p.value.viewer_can.merge || (!!checks.data?.statuses.length && checks.data.state !== "success"));
const methodLabel = (m: MergeMethod) => allMethods.find((x) => x.value === m)?.label.toLowerCase() ?? m;
function enableAuto() {
  emit("auto", {
    method: method.value,
    ...((method.value === "merge" || method.value === "squash") && title.value.trim() && title.value !== defaultTitle.value ? { commit_title: title.value.trim() } : {}),
  });
}
function merge() {
  emit("merge", {
    method: method.value,
    sha: p.value.head.sha,
    delete_branch: del.value,
    ...((method.value === "merge" || method.value === "squash") && title.value.trim() && title.value !== defaultTitle.value ? { commit_title: title.value.trim() } : {}),
  });
}
</script>

<template>
  <section class="box merge-box" aria-label="Merging">
    <template v-if="p.merged">
      <div class="row">
        <Icon name="git-merge" class="merged" />
        <p>
          <Byline v-if="p.merged_by" :who="p.merged_by" /><strong v-else>Someone</strong> merged this into <span class="mono">{{ p.base.ref }}</span>
          <template v-if="p.merged_at">{{ " " }}<RelTime :at="p.merged_at" /></template>
          <template v-if="p.merge_commit_sha"> as <RouterLink :to="commitLink(repo, p.merge_commit_sha)" class="sha">{{ shortSha(p.merge_commit_sha) }}</RouterLink></template>.
        </p>
      </div>
    </template>
    <template v-else-if="p.issue.state === 'closed'">
      <div class="row"><Icon name="git-pull-request-closed" class="text-danger" /><p>Closed with unmerged commits.</p></div>
    </template>
    <template v-else>
      <div class="row">
        <Icon :name="p.review_decision === 'approved' ? 'check' : p.review_decision === 'changes_requested' ? 'x' : 'eye'" :class="p.review_decision === 'approved' ? 'text-success' : p.review_decision === 'changes_requested' ? 'text-danger' : 'muted'" />
        <p>
          <template v-if="p.review_decision === 'approved'">Approved.</template>
          <template v-else-if="p.review_decision === 'changes_requested'">Changes requested.</template>
          <template v-else>No approving review yet.</template>
          <span v-if="p.requested_reviewers.length || p.requested_teams.length" class="secondary">
            Waiting on {{ [...p.requested_reviewers.map((r) => r.login), ...p.requested_teams.map((t) => `${t.name} (team)`)].join(", ") }}.
          </span>
        </p>
      </div>
      <div v-if="checks.data?.statuses.length" class="checks">
        <div class="row">
          <Icon :name="stateIcon[checks.data.state]" :class="stateClass[checks.data.state]" />
          <p>{{ checksHead[checks.data.state] }} <span class="secondary small">({{ summary(checks.data) }})</span></p>
          <span class="spacer" />
          <button type="button" class="btn btn-small" :aria-expanded="checksOpen" aria-controls="mb-checks" @click="showChecks = !checksOpen">
            {{ checksOpen ? "Hide checks" : "Show checks" }}
          </button>
        </div>
        <div v-show="checksOpen" id="mb-checks" class="checks-list"><ChecksList :statuses="checks.data.statuses" :repo="repo" /></div>
      </div>
      <ul v-if="approvalRules.data?.items.length" class="blockers" aria-label="Approval rules">
        <li v-for="r in approvalRules.data.items" :key="r.id" class="row">
          <Icon :name="r.satisfied ? 'check' : r.bypassed ? 'alert' : 'x'" :class="r.satisfied ? 'text-success' : r.bypassed ? 'muted' : 'text-danger'" />
          <p>
            <strong>{{ r.name }}</strong><span v-if="r.level === 'org'" class="secondary small"> (the org's)</span>:
            <template v-if="r.required_approvals">{{ r.approvals }} of {{ r.required_approvals }} approvals</template><template v-else>optional, {{ plural(r.approvals, "approval") }}</template>
            <template v-if="r.approved_by.length"> ({{ r.approved_by.map((a) => a.login).join(", ") }})</template>.
            <span class="secondary small"
              >From {{ ruleWho(r) || "nobody" }}<template v-if="r.pushers_excluded.length"
                >, not {{ r.pushers_excluded.map((a) => a.login).join(", ") }}, who pushed {{ r.pusher_approvals === "except_last_pusher" ? "the head" : "to it" }}</template
              ><template v-if="r.bypassed && !r.satisfied">; you may bypass it</template>.</span
            >
          </p>
        </li>
      </ul>
      <ul v-if="evidenceNeeded.length" class="blockers" aria-label="Required evidence">
        <li v-for="e in evidenceNeeded" :key="e.key" class="row">
          <Icon :name="e.evaluate || e.bypassed ? 'alert' : e.item.reason === 'pending' ? 'clock' : 'x'" :class="e.evaluate || e.bypassed ? 'muted' : e.item.reason === 'pending' ? 'muted' : 'text-danger'" />
          <p>
            Required evidence
            <RouterLink :to="pullLink(repo, p.number, 'evidence', e.item.number ? evidenceHash(e.item.number) : '')"><strong>{{ e.item.name }}</strong></RouterLink
            ><template v-if="e.item.signed">, signed</template>: {{ MISSING_WORDS[e.item.reason] ?? e.item.reason }}.
            <span class="secondary small">({{ e.ruleset }}<template v-if="e.evaluate">, evaluate only</template><template v-if="e.bypassed">, you may bypass it</template>)</span>
          </p>
        </li>
      </ul>
      <PullLicences :pull="p" :repo="repo" />
      <ul v-if="rulesetBlockers.length" class="blockers" aria-label="What the rules still need">
        <li v-for="b in rulesetBlockers" :key="`${b.ruleset_id}:${b.kind}`" class="row">
          <Icon :name="b.evaluate || b.bypassed ? 'alert' : 'x'" :class="b.evaluate || b.bypassed ? 'muted' : 'text-danger'" />
          <p>
            {{ b.message }}
            <span class="secondary small">({{ b.kind === "approval_rule" ? `approval rule ${b.ruleset}` : b.ruleset }}<template v-if="b.evaluate">, evaluate only</template><template v-if="b.bypassed">, you may bypass it</template>)</span>
          </p>
        </li>
      </ul>
      <OverrideStart v-if="ruleBlocks" :repo="repo" :number="p.number" @started="emit('override')" />
      <div v-if="!p.head.sha" class="row"><Icon name="alert" class="text-danger" /><p>The head branch <span class="mono">{{ headLabel(p) }}</span> is gone.</p></div>
      <div v-else-if="p.behind" class="row">
        <Icon name="sync" class="muted" />
        <p>{{ plural(p.behind, "commit") }} behind <span class="mono">{{ p.base.ref }}</span>.</p>
        <span class="spacer" />
        <template v-if="p.viewer_can.update_branch">
          <button type="button" class="btn btn-small" :disabled="busy" @click="emit('update', 'merge')">Update with a merge</button>
          <button type="button" class="btn btn-small" :disabled="busy" @click="emit('update', 'rebase')">Rebase</button>
        </template>
      </div>
      <div v-if="p.mergeable === false" class="row">
        <Icon name="alert" class="text-danger" />
        <p>
          It conflicts with <span class="mono">{{ p.base.ref }}</span><template v-if="p.conflicted_paths"> in {{ plural(p.conflicted_paths, "file") }}</template>: resolve
          them <template v-if="canResolve">here or </template>on the branch before merging.
        </p>
        <RouterLink v-if="canResolve" :to="conflictsLink(repo, p.number)" class="btn btn-small">Resolve conflicts</RouterLink>
      </div>
      <div v-else-if="p.mergeable" class="row"><Icon name="check" class="text-success" /><p>No conflicts with the base branch.</p></div>
      <div v-if="signedOnly" class="row">
        <Icon name="shield-lock" class="muted" />
        <p><span class="mono">{{ p.base.ref }}</span> takes only commits with verified signatures.</p>
      </div>
      <div v-if="p.draft" class="row">
        <Icon name="git-pull-request" class="muted" />
        <p>This is a draft: it can't be merged until it is ready for review.</p>
        <span class="spacer" />
        <button v-if="p.viewer_can.edit" type="button" class="btn btn-small" :disabled="busy" @click="emit('draft', false)">Ready for review</button>
      </div>
      <div v-if="auto" class="row auto">
        <Icon name="clock" class="text-attention" />
        <p>
          <strong>Auto-merge is on.</strong>
          <template v-if="canQueue">It will join the merge queue once nothing else blocks it.</template>
          <template v-else>It will {{ methodLabel(auto.method) }} once nothing blocks it.</template>
          <span class="secondary small">Turned on by {{ auto.enabled_by.login }} <RelTime :at="auto.enabled_at" />.</span>
          <span v-if="auto.last_error" class="small text-danger last-error">Last try: {{ auto.last_error }}</span>
        </p>
        <span class="spacer" />
        <button v-if="canAuto" type="button" class="btn btn-small" :disabled="busy" @click="emit('auto', null)">Turn off auto-merge</button>
      </div>
      <div v-if="queued" class="row queued">
        <Icon name="git-merge-queue" class="text-attention" />
        <p>
          <strong v-if="queued.state === 'batched'">Being tested in the merge queue.</strong>
          <strong v-else>Queued to merge into <span class="mono">{{ queued.base }}</span>: {{ queued.position === 1 ? "next" : `number ${queued.position}` }}.</strong>
          <span class="secondary small">
            Added by {{ queued.enqueued_by.login }} <RelTime :at="queued.enqueued_at" />; it will {{ methodLabel(queued.method) }} once its checks pass.
            <template v-if="queued.candidate_sha"> Checks run on <RouterLink :to="commitLink(repo, queued.candidate_sha)" class="sha">{{ shortSha(queued.candidate_sha) }}</RouterLink>.</template>
            <RouterLink :to="queueLink(repo, queued.base)">See the queue</RouterLink>
          </span>
        </p>
        <span class="spacer" />
        <button v-if="canQueue" type="button" class="btn btn-small" :disabled="busy" @click="emit('queue', false)">Remove from queue</button>
      </div>
      <div v-else-if="canQueue" class="queue-actions field-row">
        <button type="button" class="btn btn-primary" :disabled="busy || holdsQueue" @click="emit('queue', true)"><Icon name="git-merge-queue" />Add to merge queue</button>
        <button v-if="canAuto && !auto && holdsQueue && !p.draft && p.head.sha" type="button" class="btn" :disabled="busy" @click="emit('auto', {})">
          <Icon name="clock" />Queue when ready
        </button>
        <RouterLink :to="queueLink(repo, p.base.ref)" class="small">See the queue</RouterLink>
      </div>
      <form v-if="!canQueue && !queued && (p.viewer_can.merge || (canAuto && !auto && !p.draft))" class="merge-form" @submit.prevent="merge">
        <div class="field-row">
          <label for="mb-method" class="sr-only">How to merge</label>
          <select id="mb-method" v-model="method" class="input">
            <option v-for="m in methods" :key="m.value" :value="m.value">{{ m.label }}</option>
          </select>
          <button v-if="p.viewer_can.merge" type="submit" class="btn btn-primary" :disabled="busy || blocked"><Icon name="git-merge" />Merge pull request</button>
          <button v-if="canAuto && !auto && !p.draft && waiting" type="button" :class="['btn', p.viewer_can.merge ? '' : 'btn-primary']" :disabled="busy || !p.head.sha" @click="enableAuto">
            <Icon name="clock" />Turn on auto-merge
          </button>
        </div>
        <div v-if="method === 'merge' || method === 'squash'" class="field">
          <label for="mb-title">Commit message</label>
          <input id="mb-title" v-model="title" class="input" maxlength="256" />
        </div>
        <!-- A fork's branch is its owner's to delete. -->
        <label v-if="!p.head.cross_repo && p.viewer_can.merge" class="choice">
          <input v-model="del" type="checkbox" />
          <span><span>Delete <span class="mono">{{ p.head.ref }}</span> after merging</span></span>
        </label>
      </form>
      <p v-else-if="!p.draft && !auto && !queued && !canQueue && !p.merge_blockers?.some((b) => !b.evaluate && !b.bypassed)" class="small secondary">Only those who may merge into {{ p.base.ref }} can merge this.</p>
      <p v-if="p.viewer_can.edit && !p.draft" class="small">
        <button type="button" class="link-button" :disabled="busy" @click="emit('draft', true)">Convert to draft</button>
      </p>
    </template>
  </section>
</template>

<style scoped>
.merge-box {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  padding: var(--space-4);
  background: var(--color-surface-box-body);
}

.row {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.row p {
  margin: 0;
}

.checks-list {
  margin: var(--space-1) 0 0 var(--space-5);
}

.last-error {
  display: block;
}

.blockers {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  margin: 0;
  padding: 0;
  list-style: none;
}

.spacer {
  flex: 1;
}

.merged {
  color: var(--color-text-link);
}

.mono {
  font-family: var(--font-mono);
  font-size: var(--font-size-sm);
}

.merge-form {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  padding-top: var(--space-3);
  border-top: var(--border-width) solid var(--color-border-subtle);
}

.link-button {
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-text-link);
  font: inherit;
  cursor: pointer;
}
</style>
