<script setup lang="ts">
// An issue's sub-issues, under its description: progress, the list in its
// order, and, for those who triage, adding, moving and removing. Only the
// sub-issues the viewer can see are listed or counted. When every one is
// closed, it offers to close this issue; it never closes it by itself.
import { computed, onBeforeUnmount, ref, watch } from "vue";
import type { RelatedIssue } from "@/api/types";
import Icon from "@/components/Icon.vue";
import { issueLink, type RepoRef } from "@/lib/links";
import { ApiError } from "@/lib/load";
import { shortRef, splitName } from "@/lib/refs";
import { addSubIssue, listSubIssues, moveSubIssue, removeSubIssue } from "@/lib/relationCalls";
import { allClosed, progress, type Named } from "@/lib/relations";
import type { Thread } from "@/lib/thread";
import ConfidentialTag from "./ConfidentialTag.vue";
import IssuePicker from "./IssuePicker.vue";

const props = defineProps<{ t: Thread; repo: RepoRef }>();
const i = computed(() => props.t.issue.data!);
const items = ref<RelatedIssue[]>([]);
const adding = ref(false);
const replace = ref<Named | null>(null);
const can = computed(() => i.value.viewer_can.triage);
const p = computed(() => progress(i.value.sub_issues_summary));

async function load() {
  items.value = await listSubIssues(props.t.at);
}
watch(() => props.t.at, () => void load().catch(() => (items.value = [])), { immediate: true });
props.t.also.push(load);
onBeforeUnmount(() => {
  const k = props.t.also.indexOf(load);
  if (k >= 0) props.t.also.splice(k, 1);
});

async function add(n: Named, again = false) {
  replace.value = null;
  await props.t.act(async () => {
    try {
      await addSubIssue(props.t.at, n, again);
    } catch (e) {
      // It has a parent already: ask before moving it here.
      if (!again && e instanceof ApiError && e.problem?.code === "has_parent") replace.value = n;
      throw e;
    }
  });
}
const move = (k: number, by: -1 | 1) => {
  const list = items.value;
  const child = list[k]!;
  const j = k + by;
  return props.t.act(() => (by < 0 ? moveSubIssue(props.t.at, child, list[j], undefined) : moveSubIssue(props.t.at, child, undefined, list[j])));
};
const remove = (c: RelatedIssue) => props.t.act(() => removeSubIssue(props.t.at, c));
const exclude = computed(() => [`${props.repo.owner}/${props.repo.repo}#${i.value.number}`, ...items.value.map((c) => `${c.repository}#${c.number}`)]);
</script>

<template>
  <section v-if="i.sub_issues_summary.total || items.length || can" class="box" aria-labelledby="s-sub-issues">
    <header class="box-header head">
      <h2 id="s-sub-issues" class="h2">Sub-issues</h2>
      <template v-if="i.sub_issues_summary.total">
        <progress class="bar" max="100" :value="p.percent" :aria-label="`${p.text} closed`" />
        <span class="small secondary">{{ p.text }}</span>
      </template>
      <button v-if="can" type="button" class="btn btn-small" :aria-expanded="adding" @click="adding = !adding"><Icon name="plus" />Add</button>
    </header>
    <div v-if="allClosed(i)" class="notice small" role="status">
      <Icon name="check" class="text-success" />
      <span class="grow">All {{ i.sub_issues_summary.total }} sub-issue{{ i.sub_issues_summary.total === 1 ? " is" : "s are" }} closed.</span>
      <button v-if="i.viewer_can.close" type="button" class="btn btn-small" :disabled="t.busy" @click="t.setState('closed', 'completed', '')">
        <Icon name="issue-closed" />Close this issue
      </button>
    </div>
    <div v-if="adding" class="add">
      <IssuePicker id="sub-pick" :repo="repo" label="Add a sub-issue" :busy="t.busy" :exclude="exclude" @pick="(n) => add(n)" />
      <p v-if="replace" class="small">
        That issue has a parent already.
        <button type="button" class="link-button" :disabled="t.busy" @click="add(replace!, true)">Move it here</button>
      </p>
    </div>
    <ol v-if="items.length" class="list">
      <li v-for="(c, k) in items" :key="c.id">
        <Icon v-if="c.state === 'open'" name="issue-opened" class="text-success" label="Open issue" />
        <Icon v-else name="issue-closed" class="done" label="Closed issue" />
        <div class="main">
          <RouterLink :to="issueLink(splitName(c.repository), c.number)">{{ c.title }}</RouterLink>
          <span class="muted small"> {{ shortRef(repo, splitName(c.repository), c.number) }}</span>
          <ConfidentialTag v-if="c.confidential" />
        </div>
        <template v-if="can">
          <button type="button" class="btn btn-small icon-btn" :disabled="t.busy || k === 0" :aria-label="`Move ${c.title} up`" @click="move(k, -1)"><Icon name="arrow-up" /></button>
          <button type="button" class="btn btn-small icon-btn" :disabled="t.busy || k === items.length - 1" :aria-label="`Move ${c.title} down`" @click="move(k, 1)">
            <Icon name="arrow-down" />
          </button>
          <button type="button" class="btn btn-small icon-btn" :disabled="t.busy" :aria-label="`Remove ${c.title} from the sub-issues`" @click="remove(c)"><Icon name="x" /></button>
        </template>
      </li>
    </ol>
    <p v-else-if="!adding" class="small muted empty">No sub-issues yet.</p>
  </section>
</template>

<style scoped>
.h2 {
  margin: 0;
  font-size: var(--font-size-sm);
  font-weight: var(--font-weight-semibold);
}

.head {
  display: flex;
  gap: var(--space-2);
  align-items: center;
}

.head .h2 {
  flex: 1;
}

.bar {
  width: 6rem;
  height: 0.5rem;
  accent-color: var(--color-success-text);
}

.notice,
.add {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  padding: var(--space-2) var(--space-3);
  border-bottom: var(--border-width) solid var(--color-border-default);
}

.notice {
  flex-direction: row;
  align-items: center;
  background: var(--color-state-open-bg);
}

.grow {
  flex: 1;
}

.list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.list li {
  display: flex;
  gap: var(--space-2);
  align-items: center;
  padding: var(--space-2) var(--space-3);
}

.list li + li {
  border-top: var(--border-width) solid var(--color-border-subtle);
}

.main {
  flex: 1;
  min-width: 0;
  overflow-wrap: anywhere;
}

.empty {
  margin: 0;
  padding: var(--space-2) var(--space-3);
}

.done {
  color: var(--color-text-secondary);
}
</style>
