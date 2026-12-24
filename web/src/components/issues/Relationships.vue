<script setup lang="ts">
// The sidebar's relationships: the parent, what blocks this issue, what it
// blocks, and what relates to it. Issues the viewer can't see aren't
// listed. Those who triage add and remove them.
import { computed, onBeforeUnmount, reactive, ref, watch } from "vue";
import type { RelatedIssue } from "@/api/types";
import Icon from "@/components/Icon.vue";
import { issueLink, type RepoRef } from "@/lib/links";
import { shortRef, splitName } from "@/lib/refs";
import { addLink, listLinks, removeLink, removeSubIssue } from "@/lib/relationCalls";
import type { LinkKind, Named } from "@/lib/relations";
import type { Thread } from "@/lib/thread";
import ConfidentialTag from "./ConfidentialTag.vue";
import IssuePicker from "./IssuePicker.vue";

const props = defineProps<{ t: Thread; repo: RepoRef }>();
const i = computed(() => props.t.issue.data!);
const can = computed(() => i.value.viewer_can.triage);
const KINDS: { kind: LinkKind; title: string }[] = [
  { kind: "blocked_by", title: "Blocked by" },
  { kind: "blocking", title: "Blocking" },
  { kind: "related", title: "Related" },
];
const lists = reactive<Record<LinkKind, RelatedIssue[]>>({ blocked_by: [], blocking: [], related: [] });
const adding = ref(false);
const kind = ref<LinkKind>("blocked_by");

async function load() {
  const [a, b, c] = await Promise.all(KINDS.map((k) => listLinks(props.t.at, k.kind)));
  Object.assign(lists, { blocked_by: a, blocking: b, related: c });
}
watch(() => props.t.at, () => void load().catch(() => Object.assign(lists, { blocked_by: [], blocking: [], related: [] })), { immediate: true });
props.t.also.push(load);
onBeforeUnmount(() => {
  const k = props.t.also.indexOf(load);
  if (k >= 0) props.t.also.splice(k, 1);
});

const any = computed(() => !!i.value.parent || KINDS.some((k) => lists[k.kind].length));
const add = (n: Named) => props.t.act(() => addLink(props.t.at, kind.value, n));
const remove = (k: LinkKind, o: RelatedIssue) => props.t.act(() => removeLink(props.t.at, k, o, i.value));
const leaveParent = () => {
  const p = i.value.parent!;
  return props.t.act(() => removeSubIssue({ ...splitName(p.repository), number: p.number }, { ...p, id: i.value.id }));
};
const exclude = computed(() => [`${props.repo.owner}/${props.repo.repo}#${i.value.number}`, ...lists[kind.value].map((o) => `${o.repository}#${o.number}`)]);
</script>

<template>
  <section v-if="any || can" class="side-section" aria-labelledby="s-relationships">
    <div class="side-head">
      <h2 id="s-relationships" class="h2">Relationships</h2>
      <button v-if="can" type="button" class="btn btn-small icon-btn" aria-label="Edit relationships" :aria-expanded="adding" @click="adding = !adding"><Icon name="gear" /></button>
    </div>
    <div v-if="adding" class="add">
      <label for="rel-kind" class="sr-only">Relationship</label>
      <select id="rel-kind" v-model="kind" class="input input-small">
        <option value="blocked_by">Blocked by</option>
        <option value="blocking">Blocking</option>
        <option value="related">Related</option>
      </select>
      <IssuePicker id="rel-pick" :repo="repo" label="Add a relationship" :busy="t.busy" :exclude="exclude" @pick="add" />
    </div>
    <p v-if="!any" class="small muted">None yet</p>
    <template v-if="i.parent">
      <h3 class="h3">Parent</h3>
      <ul class="list">
        <li>
          <Icon name="issue-tracked-by" class="muted" />
          <div class="main">
            <RouterLink :to="issueLink(splitName(i.parent.repository), i.parent.number)" class="small">{{ i.parent.title }}</RouterLink>
            <span class="muted small where">{{ shortRef(repo, splitName(i.parent.repository), i.parent.number) }}</span>
            <ConfidentialTag v-if="i.parent.confidential" />
          </div>
          <button v-if="adding" type="button" class="btn btn-small icon-btn" :disabled="t.busy" aria-label="Remove the parent" @click="leaveParent"><Icon name="x" /></button>
        </li>
      </ul>
    </template>
    <template v-for="k in KINDS" :key="k.kind">
      <template v-if="lists[k.kind].length">
        <h3 class="h3">
          {{ k.title }}
          <span v-if="k.kind === 'blocked_by' && i.issue_dependencies_summary.blocked_by" class="muted">({{ i.issue_dependencies_summary.blocked_by }} open)</span>
        </h3>
        <ul class="list">
          <li v-for="o in lists[k.kind]" :key="o.id">
            <Icon v-if="k.kind === 'blocked_by' && o.state === 'open'" name="blocked" class="text-danger" label="Open, and blocking this" />
            <Icon v-else-if="o.state === 'open'" name="issue-opened" class="text-success" label="Open issue" />
            <Icon v-else name="issue-closed" class="done" label="Closed issue" />
            <div class="main">
              <RouterLink :to="issueLink(splitName(o.repository), o.number)" class="small">{{ o.title }}</RouterLink>
              <span class="muted small where">{{ shortRef(repo, splitName(o.repository), o.number) }}</span>
              <ConfidentialTag v-if="o.confidential" />
            </div>
            <button v-if="adding" type="button" class="btn btn-small icon-btn" :disabled="t.busy" :aria-label="`Remove ${o.title} from ${k.title}`" @click="remove(k.kind, o)">
              <Icon name="x" />
            </button>
          </li>
        </ul>
      </template>
    </template>
  </section>
</template>

<style scoped>
.h2 {
  margin: 0;
  font-size: var(--font-size-sm);
  font-weight: var(--font-weight-semibold);
}

.h3 {
  margin: var(--space-1) 0 0;
  font-size: var(--font-size-xs);
  font-weight: var(--font-weight-semibold);
  color: var(--color-text-secondary);
}

.add {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.list {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  margin: 0;
  padding: 0;
  list-style: none;
}

.list li {
  display: flex;
  gap: var(--space-2);
}

.main {
  flex: 1;
  min-width: 0;
  overflow-wrap: anywhere;
}

.where {
  display: block;
}

.done {
  color: var(--color-text-secondary);
}
</style>
