<script setup lang="ts">
// Edits one of an item's issue's own columns in place: its title, its
// assignees, its labels or its milestone, through the issue's API as its
// page does, so it needs what the issue needs on its repo (viewer_can),
// not the project. After each write the item is read again, and given
// back; one the reader can no longer see is gone. Escape, or Done, ends
// it; a title sets on Enter or on leaving it, a milestone once chosen.
import { computed, nextTick, onMounted, ref, watch } from "vue";
import type { Label, Milestone, ProjectItem } from "@/api/types";
import Avatar from "@/components/Avatar.vue";
import Icon from "@/components/Icon.vue";
import LabelChip from "@/components/LabelChip.vue";
import { refusal, type ProjectAt } from "@/lib/projectCalls";
import { addIssueLabel, assignIssue, removeIssueLabel, renameIssue, repoLabels, repoMilestones, reread, setIssueMilestone, unassignIssue } from "@/lib/projectPage";
import { itemTitle, loginsToAdd, milestoneOf, type IssueEdit } from "@/lib/projects";

const props = defineProps<{
  at: ProjectAt;
  item: ProjectItem;
  edit: IssueEdit;
  /** An id for its first control, for a label beside it. */
  id?: string | undefined;
  /** Take the focus when shown, as a cell's editor does. */
  focus?: boolean | undefined;
  /** A cell's: drawn over the rows below, with a Done button. */
  floating?: boolean | undefined;
}>();
const emit = defineEmits<{ changed: [it: ProjectItem]; gone: [id: string]; failed: [message: string]; done: [] }>();
const c = computed(() => props.item.content!);
const busy = ref(false);
const name = computed(() => itemTitle(props.item) || "this item");

async function write(f: () => Promise<unknown>) {
  busy.value = true;
  emit("failed", "");
  try {
    await f();
    const fresh = await reread(props.at, props.item);
    if (fresh) emit("changed", fresh);
    else emit("gone", props.item.id);
  } catch (e) {
    emit("failed", refusal(e));
  } finally {
    busy.value = false;
  }
}

// ---- title
const title = ref(c.value.title);
let sent = c.value.title;
async function setTitle() {
  const t = title.value.trim();
  if (!t || t === sent) {
    title.value = sent;
    if (props.floating) emit("done");
    return;
  }
  sent = t;
  await write(() => renameIssue(props.item, t));
  if (props.floating) emit("done");
}
// Escape puts a title back; in a cell it ends the editor there, and in
// the details it closes them, as their other editors do.
function escape(e: KeyboardEvent) {
  if (props.edit === "title") title.value = sent;
  if (!props.floating) return;
  e.stopPropagation();
  e.preventDefault();
  emit("done");
}

// ---- labels and milestones, the repo's
const labels = ref<Label[]>([]);
const milestones = ref<Milestone[]>([]);
const loading = ref(false);
const has = (l: Label) => c.value.labels.some((x) => x.id === l.id);
const toggle = (l: Label) => write(() => (has(l) ? removeIssueLabel(props.item, l) : addIssueLabel(props.item, l)));
const current = computed(() => milestoneOf(c.value.milestone, milestones.value));
// One it has that isn't open isn't among the repo's to choose.
const CLOSED = "closed";
const was = computed(() => current.value?.id ?? (c.value.milestone ? CLOSED : ""));
const chosen = ref("");
// What it has, as the item read back (or another's change) says.
watch(was, (w) => (chosen.value = w));
async function setMilestone() {
  if (chosen.value === was.value || chosen.value === CLOSED) return;
  const m = milestones.value.find((x) => x.id === chosen.value) ?? null;
  await write(() => setIssueMilestone(props.item, m));
  if (props.floating) return emit("done");
  // Refused, it shows what it has still.
  await nextTick();
  chosen.value = was.value;
}

// ---- assignees
const logins = ref("");
async function assign() {
  const add = loginsToAdd(logins.value, c.value.assignees);
  if (!add.length) return;
  await write(() => assignIssue(props.item, add));
  logins.value = "";
}
const unassign = (login: string) => write(() => unassignIssue(props.item, login));

const root = ref<HTMLElement>();
onMounted(async () => {
  if (props.edit === "labels" || props.edit === "milestone") {
    loading.value = true;
    try {
      if (props.edit === "labels") labels.value = await repoLabels(props.item);
      else {
        milestones.value = await repoMilestones(props.item);
        chosen.value = was.value;
      }
    } catch (e) {
      emit("failed", refusal(e));
    } finally {
      loading.value = false;
    }
  }
  if (props.focus) {
    await nextTick();
    root.value?.querySelector<HTMLElement>("input, select, button")?.focus();
  }
});
</script>

<template>
  <div ref="root" class="issue-editor" :class="{ floating }" @keydown.escape="escape">
    <input
      v-if="edit === 'title'"
      :id="id"
      v-model="title"
      class="input input-small"
      maxlength="256"
      autocomplete="off"
      :aria-label="`Title of ${name}`"
      :disabled="busy"
      required
      @keydown.enter.prevent="setTitle"
      @blur="setTitle"
    />

    <template v-else-if="edit === 'assignees'">
      <ul v-if="c.assignees.length" class="list" :aria-label="`Assignees of ${name}`">
        <li v-for="a in c.assignees" :key="a.login" class="person">
          <Avatar :name="a.login" :src="a.avatar_url" :size="20" />{{ a.login }}
          <button type="button" class="btn btn-small icon-btn" :aria-label="`Unassign ${a.login}`" :disabled="busy" @click="unassign(a.login)"><Icon name="x" /></button>
        </li>
      </ul>
      <form class="field-row" @submit.prevent="assign">
        <input
          :id="id"
          v-model="logins"
          class="input input-small grow"
          placeholder="Login"
          autocomplete="off"
          spellcheck="false"
          :aria-label="`Logins to assign to ${name}`"
          :disabled="busy"
        />
        <button type="submit" class="btn btn-small" :disabled="busy || !logins.trim()">Assign</button>
      </form>
      <p v-if="c.confidential" class="small muted">Whoever you assign can read this confidential issue.</p>
    </template>

    <template v-else-if="edit === 'labels'">
      <p v-if="loading" class="small muted">Loading the labels…</p>
      <ul v-else class="list picker" :aria-label="`Labels of ${name}`">
        <li v-for="l in labels" :key="l.id">
          <label class="choice">
            <input type="checkbox" :checked="has(l)" :disabled="busy" @change="toggle(l)" />
            <LabelChip :name="l.name" :color="l.color" :description="l.description" />
          </label>
        </li>
        <li v-if="!labels.length" class="small muted">The repository has no labels.</li>
      </ul>
    </template>

    <template v-else>
      <select :id="id" v-model="chosen" class="input input-small" :aria-label="`Milestone of ${name}`" :disabled="busy || loading" @change="setMilestone">
        <option value="">None</option>
        <option v-if="c.milestone && !current" :value="CLOSED" disabled>{{ c.milestone }} (not open)</option>
        <option v-for="m in milestones" :key="m.id" :value="m.id">{{ m.title }}</option>
      </select>
    </template>

    <div v-if="floating && edit !== 'title'" class="done">
      <button type="button" class="btn btn-small" @click="emit('done')"><Icon name="check" />Done</button>
    </div>
  </div>
</template>

<style scoped>
.issue-editor {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  min-width: 12rem;
}

.floating {
  position: absolute;
  z-index: 10;
  top: 0;
  left: 0;
  right: 0;
  padding: var(--space-2);
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
  background: var(--color-surface-page);
  box-shadow: var(--shadow-overlay, 0 8px 24px rgb(0 0 0 / 20%));
}

.list {
  margin: 0;
  padding: 0;
  list-style: none;
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.picker {
  max-height: 16rem;
  overflow-y: auto;
}

.person {
  display: flex;
  align-items: center;
  gap: 4px;
  font-size: var(--font-size-sm);
}

.person .btn {
  margin-left: auto;
}

.choice {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  cursor: pointer;
}

.grow {
  flex: 1;
  min-width: 0;
}

.input-small {
  height: var(--control-height-small);
  padding: 0 8px;
}

.icon-btn {
  padding: 0 6px;
}

.done {
  display: flex;
  justify-content: flex-end;
}
</style>
