<script setup lang="ts">
// The box above the composer: where the pull request stands (draft, review
// decision, behind its base, conflicts) and, for those who may, merging
// and updating the branch. Merge sends the head commit shown, so a push
// since then is refused (409 head_moved) rather than merged unseen.
import { headLabel } from "@/lib/pulls";
import { computed, ref, watch } from "vue";
import type { MergeMethod, Pull } from "@/api/types";
import Icon from "@/components/Icon.vue";
import RelTime from "@/components/RelTime.vue";
import { shortSha } from "@/lib/format";
import { commitLink, type RepoRef } from "@/lib/links";
import { plural } from "@/lib/format";
import ChecksList from "@/components/checks/ChecksList.vue";
import { stateClass, stateIcon, summary, useStatus } from "@/lib/statuses";

const props = defineProps<{ pull: Pull; repo: RepoRef; busy: boolean }>();
const emit = defineEmits<{
  merge: [body: { method: MergeMethod; sha: string; delete_branch: boolean; commit_title?: string }];
  update: [method: "merge" | "rebase"];
  draft: [draft: boolean];
}>();
const p = computed(() => props.pull);
const method = ref<MergeMethod>("merge");
const title = ref("");
const del = ref(false);
const defaultTitle = computed(() =>
  method.value === "squash" ? `${p.value.issue.title} (#${p.value.number})` : `Merge pull request #${p.value.number} from ${headLabel(p.value)}`,
);
watch(defaultTitle, (t) => (title.value = t), { immediate: true });
const methods: { value: MergeMethod; label: string }[] = [
  { value: "merge", label: "Create a merge commit" },
  { value: "squash", label: "Squash and merge" },
  { value: "rebase", label: "Rebase and merge" },
  { value: "fast_forward", label: "Fast-forward" },
];
// The head's checks, read again whenever the page reloads the pull request.
const checks = useStatus(() => ({ repo: props.repo, sha: p.value.head.sha || undefined }));
watch(() => props.pull, () => checks.reload());
const showChecks = ref<boolean | null>(null);
const checksOpen = computed(() => showChecks.value ?? checks.data?.state !== "success");
const checksHead: Record<string, string> = { success: "All checks have passed", failure: "Some checks failed", error: "Some checks errored", pending: "Some checks haven't finished" };
const blocked = computed(() => p.value.draft || p.value.mergeable === false || !p.value.head.sha);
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
          <strong>{{ p.merged_by?.login ?? "Someone" }}</strong> merged this into <span class="mono">{{ p.base.ref }}</span>
          <template v-if="p.merged_at"> <RelTime :at="p.merged_at" /></template>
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
        <div v-show="checksOpen" id="mb-checks" class="checks-list"><ChecksList :statuses="checks.data.statuses" /></div>
      </div>
      <ul v-if="p.merge_blockers?.length" class="blockers" aria-label="What the rules still need">
        <li v-for="b in p.merge_blockers" :key="`${b.ruleset_id}:${b.kind}`" class="row">
          <Icon :name="b.evaluate || b.bypassed ? 'alert' : 'x'" :class="b.evaluate || b.bypassed ? 'muted' : 'text-danger'" />
          <p>
            {{ b.message }}
            <span class="secondary small">({{ b.ruleset }}<template v-if="b.evaluate">, evaluate only</template><template v-if="b.bypassed">, you may bypass it</template>)</span>
          </p>
        </li>
      </ul>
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
          them on the branch before merging.
        </p>
      </div>
      <div v-else-if="p.mergeable" class="row"><Icon name="check" class="text-success" /><p>No conflicts with the base branch.</p></div>
      <div v-if="p.draft" class="row">
        <Icon name="git-pull-request" class="muted" />
        <p>This is a draft: it can't be merged until it is ready for review.</p>
        <span class="spacer" />
        <button v-if="p.viewer_can.edit" type="button" class="btn btn-small" :disabled="busy" @click="emit('draft', false)">Ready for review</button>
      </div>
      <form v-if="p.viewer_can.merge" class="merge-form" @submit.prevent="merge">
        <div class="field-row">
          <label for="mb-method" class="sr-only">How to merge</label>
          <select id="mb-method" v-model="method" class="input">
            <option v-for="m in methods" :key="m.value" :value="m.value">{{ m.label }}</option>
          </select>
          <button type="submit" class="btn btn-primary" :disabled="busy || blocked"><Icon name="git-merge" />Merge pull request</button>
        </div>
        <div v-if="method === 'merge' || method === 'squash'" class="field">
          <label for="mb-title">Commit message</label>
          <input id="mb-title" v-model="title" class="input" maxlength="256" />
        </div>
        <!-- A fork's branch is its owner's to delete. -->
        <label v-if="!p.head.cross_repo" class="choice">
          <input v-model="del" type="checkbox" />
          <span><span>Delete <span class="mono">{{ p.head.ref }}</span> after merging</span></span>
        </label>
      </form>
      <p v-else-if="!p.draft && !p.merge_blockers?.some((b) => !b.evaluate && !b.bypassed)" class="small secondary">Only those who may merge into {{ p.base.ref }} can merge this.</p>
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
