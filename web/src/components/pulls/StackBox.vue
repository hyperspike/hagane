<script setup lang="ts">
// The stack a pull request is in: those it's stacked on (its base is the
// one below's head) and those stacked on it, bottom first, this one
// marked. Its bottom may still be on one that has merged: restack moves
// it to that one's base. Merging the stack merges those below this one
// and this one, bottom first, into the stack's base.
import { computed, ref } from "vue";
import type { MergeMethod, Pull, PullStack } from "@/api/types";
import Icon from "@/components/Icon.vue";
import { plural } from "@/lib/format";
import { pullLink, treeLink, type RepoRef } from "@/lib/links";

const props = defineProps<{ stack: PullStack; pull: Pull; repo: RepoRef; busy: boolean; canMerge: boolean; note?: string }>();
const emit = defineEmits<{
  restack: [];
  merge: [body: { method: MergeMethod; sha: string; delete_branches: boolean }];
}>();

const decision: Record<string, string> = { approved: "Approved", changes_requested: "Changes requested" };
const here = computed(() => props.stack.pulls.findIndex((e) => e.current));
// Those this merges: from the bottom up to this one.
const merging = computed(() => (here.value > 0 ? props.stack.pulls.slice(0, here.value + 1) : []));
const restack = computed(() => props.stack.pulls[0]?.restack);
const open = computed(() => props.pull.issue.state === "open" && !props.pull.merged);
const canStack = computed(() => open.value && props.canMerge && merging.value.length > 1 && !props.pull.merge_queue_entry);
// Merged on its own, the list says nothing the note doesn't.
const listed = computed(() => open.value || props.stack.pulls.length > 1);
const drafts = computed(() => merging.value.filter((e) => e.draft).length);

const confirming = ref(false);
const method = ref<MergeMethod>("squash");
const del = ref(true);
const methods: { value: MergeMethod; label: string }[] = [
  { value: "squash", label: "Squash each" },
  { value: "rebase", label: "Rebase each" },
  { value: "merge", label: "A merge commit each" },
];
function merge() {
  emit("merge", { method: method.value, sha: props.pull.head.sha, delete_branches: del.value });
  confirming.value = false;
}
</script>

<template>
  <section class="box stack-box" aria-labelledby="stack-h">
    <header class="box-header head">
      <Icon name="stack" class="muted" />
      <h2 id="stack-h" class="h">Stack</h2>
      <span v-if="listed" class="muted small">{{ plural(stack.pulls.length, "pull request") }} onto <RouterLink :to="treeLink(repo, stack.base)" class="branch">{{ stack.base }}</RouterLink></span>
    </header>
    <p v-if="restack" class="box-row warn small">
      <Icon name="alert" class="text-attention" />
      <span class="grow">
        <RouterLink :to="pullLink(repo, restack)">#{{ restack }}</RouterLink>, which
        <template v-if="stack.pulls[0]!.current">this</template><template v-else>#{{ stack.pulls[0]!.number }}</template>
        is stacked on, has merged. Restack to move it onto that one's base<template v-if="stack.pulls.length > 1"> and the rest with it</template>.
      </span>
      <button v-if="canMerge" type="button" class="btn btn-small" :disabled="busy" @click="emit('restack')">Restack</button>
    </p>
    <ol v-if="listed" class="list" reversed>
      <li v-for="e in [...stack.pulls].reverse()" :key="e.number" class="box-row entry" :class="{ current: e.current }" :aria-current="e.current ? 'true' : undefined">
        <span class="rail" aria-hidden="true"><span class="dot" /></span>
        <Icon name="git-pull-request" :class="e.draft ? 'muted' : 'text-success'" :label="e.draft ? 'Draft' : 'Open'" />
        <div class="main">
          <p class="title-line">
            <RouterLink v-if="!e.current" :to="pullLink(repo, e.number)" class="title">{{ e.title }}</RouterLink>
            <strong v-else class="title">{{ e.title }}</strong>
            <span class="muted">#{{ e.number }}</span>
          </p>
          <p class="muted small ellipsis">
            <span class="branch">{{ e.head }}</span> into <span class="branch">{{ e.base }}</span>
            <template v-if="e.draft"> · draft</template>
            <template v-if="decision[e.review_decision]"> · <span :class="e.review_decision === 'approved' ? 'text-success' : 'text-danger'">{{ decision[e.review_decision] }}</span></template>
          </p>
        </div>
      </li>
    </ol>
    <p v-if="note" class="box-row small" role="status">{{ note }}</p>
    <div v-if="canStack" class="box-row actions">
      <template v-if="!confirming">
        <span class="small muted grow">Merge {{ merging.length === stack.pulls.length ? "the whole stack" : `this and the ${plural(merging.length - 1, "one")} below` }}, bottom first.</span>
        <button type="button" class="btn btn-small" :disabled="busy || drafts > 0" :title="drafts ? 'A draft in the stack must be marked ready first' : undefined" @click="confirming = true">
          <Icon name="git-merge" />Merge stack ({{ merging.length }})
        </button>
      </template>
      <form v-else class="confirm" @submit.prevent="merge">
        <label for="stack-method" class="sr-only">How to merge each</label>
        <select id="stack-method" v-model="method" class="input input-small">
          <option v-for="m in methods" :key="m.value" :value="m.value">{{ m.label }}</option>
        </select>
        <label class="small check"><input v-model="del" type="checkbox" /> Delete their branches</label>
        <span class="grow" />
        <button type="button" class="btn btn-small" @click="confirming = false">Cancel</button>
        <button type="submit" class="btn btn-small btn-primary" :disabled="busy">Merge {{ plural(merging.length, "pull request") }}</button>
      </form>
    </div>
  </section>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.head {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  flex-wrap: wrap;
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.entry {
  display: flex;
  align-items: flex-start;
  gap: var(--space-2);
}

.entry.current {
  background: var(--color-surface-inset);
}

.rail {
  display: inline-flex;
  justify-content: flex-end;
  width: 12px;
  padding-top: 6px;
}

.dot {
  width: 8px;
  height: 8px;
  border-radius: 50%;
  border: 2px solid var(--color-text-muted);
}

.current .dot {
  background: var(--color-text-muted);
}

.main {
  flex: 1;
  min-width: 0;
}

.title-line {
  margin: 0;
  display: flex;
  flex-wrap: wrap;
  gap: 0 var(--space-2);
  align-items: baseline;
}

.main p {
  margin: 0;
}

.warn {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}

.actions,
.confirm {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  flex-wrap: wrap;
}

.confirm {
  width: 100%;
}

.check {
  display: inline-flex;
  align-items: center;
  gap: var(--space-1);
}
</style>
