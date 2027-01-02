<script setup lang="ts">
// One cell of a project's table: the issue's own data, a field's value,
// or an issue field's. A field's cell, and an issue field's that the owner
// defines, is edited in place by those who may: Enter or a click opens
// the editor. So are an issue's title, assignees, labels and milestone,
// by those its viewer_can lets, whatever the project lets: those are
// written to the issue, and the item read again. The API says no when the
// person may not change the issue.
import { computed, nextTick, ref } from "vue";
import type { ProjectItem } from "@/api/types";
import Avatar from "@/components/Avatar.vue";
import Icon from "@/components/Icon.vue";
import LabelChip from "@/components/LabelChip.vue";
import { issueLink, pullLink } from "@/lib/links";
import { splitName } from "@/lib/refs";
import { COLORS } from "@/lib/planning";
import type { ProjectAt } from "@/lib/projectCalls";
import { cellText, editText, isIssueEdit, issueEditable, itemTitle, valueOf, type Column, type IssueFieldDef } from "@/lib/projects";
import IssueEditor from "./IssueEditor.vue";
import ItemTitle from "./ItemTitle.vue";
import ValueEditor from "./ValueEditor.vue";

const props = defineProps<{
  at: ProjectAt;
  item: ProjectItem;
  column: Column;
  /** The project's fields may be set: project.write, and the project open. */
  canWrite: boolean;
  /** The project is closed: nothing of its items is changed from it, not even their issues. */
  closed: boolean;
  busy: boolean;
  issueDefs: IssueFieldDef[];
}>();
const emit = defineEmits<{ set: [raw: string]; open: []; changed: [it: ProjectItem]; gone: [id: string]; failed: [message: string] }>();
const editing = ref(false);
const c = computed(() => props.item.content);

const def = computed(() => (props.column.kind === "issue_field" ? props.issueDefs.find((f) => f.id === (props.column as { issueField: { id: string } }).issueField.id) : undefined));
// An issue field is the issue's, set by those who triage it: a draft has none, and a field the owner doesn't define can't be set from here.
const editable = computed(() =>
  props.column.kind === "field" ? props.canWrite : props.column.kind === "issue_field" && !props.closed && !!c.value?.viewer_can.triage && !!def.value,
);
// One of the issue's own columns, edited through the issue.
const issueEdit = computed(() =>
  !props.closed && props.column.kind === "builtin" && isIssueEdit(props.column.builtin) && issueEditable(props.item, props.column.builtin) ? props.column.builtin : undefined,
);
const opener = ref<HTMLButtonElement>();
async function doneIssue() {
  editing.value = false;
  await nextTick();
  opener.value?.focus();
}
const kind = computed(() => (props.column.kind === "field" ? props.column.field.data_type : (def.value?.data_type ?? "text")));
const start = computed(() => {
  const col = props.column;
  if (col.kind === "field") return editText(col.field, valueOf(props.item, col.field.id));
  if (col.kind === "issue_field") {
    const v = c.value?.issue_field_values.find((x) => x.issue_field_id === col.issueField.id);
    if (!v) return "";
    return v.single_select_option?.id ?? String(v.value ?? "");
  }
  return "";
});
const option = computed(() => (props.column.kind === "field" ? valueOf(props.item, props.column.field.id)?.single_select_option : undefined));
const text = computed(() => cellText(props.item, props.column));
function set(raw: string) {
  editing.value = false;
  emit("set", raw);
}
</script>

<template>
  <div class="cell">
    <IssueEditor
      v-if="issueEdit && editing"
      :at="at"
      :item="item"
      :edit="issueEdit"
      focus
      floating
      @changed="(it) => emit('changed', it)"
      @gone="(id) => emit('gone', id)"
      @failed="(m) => emit('failed', m)"
      @done="doneIssue"
    />
    <span v-if="issueEdit === 'title'" class="title-edit">
      <ItemTitle :item="item" />
      <button ref="opener" type="button" class="btn btn-small icon-btn edit" :aria-label="`Edit the title of ${itemTitle(item)}`" :disabled="busy" @click="editing = true"><Icon name="pencil" /></button>
    </span>
    <button
      v-else-if="issueEdit"
      ref="opener"
      type="button"
      class="value"
      :aria-label="`${column.name} of ${itemTitle(item) || 'this item'}: ${text || 'none'}. Edit`"
      :disabled="busy"
      @click="editing = true"
    >
      <span v-if="issueEdit === 'assignees' && c!.assignees.length" class="people">
        <span v-for="a in c!.assignees" :key="a.login" class="person"><Avatar :name="a.login" :src="a.avatar_url" :size="20" />{{ a.login }}</span>
      </span>
      <span v-else-if="issueEdit === 'labels' && c!.labels.length" class="chips">
        <LabelChip v-for="l in c!.labels" :key="l.id" :name="l.name" :color="l.color" :description="l.description" />
      </span>
      <span v-else-if="text">{{ text }}</span>
      <span v-else class="muted">&nbsp;</span>
    </button>
    <template v-else-if="column.kind === 'builtin'">
      <ItemTitle v-if="column.builtin === 'title'" :item="item" @open="$emit('open')" />
      <span v-else-if="column.builtin === 'assignees' && c" class="people">
        <span v-for="a in c.assignees" :key="a.login" class="person"><Avatar :name="a.login" :src="a.avatar_url" :size="20" />{{ a.login }}</span>
      </span>
      <span v-else-if="column.builtin === 'labels' && c" class="chips">
        <LabelChip v-for="l in c.labels" :key="l.id" :name="l.name" :color="l.color" :description="l.description" />
      </span>
      <span v-else-if="column.builtin === 'repository' && c" class="small">{{ c.repository.owner }}/{{ c.repository.name }}</span>
      <span v-else-if="column.builtin === 'linked_pull_requests' && c" class="chips">
        <RouterLink v-for="p in c.linked_pull_requests ?? []" :key="`${p.repository}#${p.number}`" :to="pullLink(splitName(p.repository), p.number)" class="small" :title="p.title">
          <Icon name="git-pull-request" :size="12" />{{ p.repository }}#{{ p.number }}
        </RouterLink>
      </span>
      <RouterLink v-else-if="column.builtin === 'parent_issue' && c?.parent" :to="issueLink(splitName(c.parent.repository), c.parent.number)" class="small">
        {{ c.parent.title }} <span class="muted">{{ c.parent.repository }}#{{ c.parent.number }}</span>
      </RouterLink>
      <span v-else-if="column.builtin === 'sub_issues_progress' && c?.sub_issues_summary?.total" class="progress small">
        <progress max="100" :value="c.sub_issues_summary.percent_completed" :aria-label="`${text} sub-issues closed`" />{{ text }}
      </span>
      <span v-else-if="column.builtin === 'reviewers' && c" class="people">
        <span v-for="r in c.reviewers ?? []" :key="r.login" class="person"><Avatar :name="r.login" :src="r.avatar_url" :size="20" />{{ r.login }}</span>
      </span>
      <span v-else>{{ text }}</span>
    </template>
    <ValueEditor
      v-else-if="editing"
      :kind="kind"
      :label="`${column.name} of ${itemTitle(item) || 'this item'}`"
      :value="start"
      :options="column.kind === 'field' ? column.field.options : def?.options"
      :iterations="column.kind === 'field' ? column.field.configuration?.iterations : undefined"
      :completed="column.kind === 'field' ? column.field.configuration?.completed_iterations : undefined"
      :disabled="busy"
      focus
      @set="set"
      @cancel="editing = false"
    />
    <button v-else-if="editable" type="button" class="value" :aria-label="`${column.name} of ${itemTitle(item) || 'this item'}: ${text || 'none'}. Edit`" :disabled="busy" @click="editing = true">
      <LabelChip v-if="option" :name="option.name" :color="COLORS[option.color]" :description="option.description" />
      <span v-else-if="text">{{ text }}</span>
      <span v-else class="muted">&nbsp;</span>
    </button>
    <span v-else>{{ text }}</span>
  </div>
</template>

<style scoped>
.cell {
  position: relative;
  min-width: 0;
}

.title-edit {
  display: inline-flex;
  align-items: flex-start;
  gap: var(--space-1);
}

/* Faded, not hidden, so the keyboard still reaches it. */
.edit {
  opacity: 0;
  padding: 0 6px;
}

.cell:hover .edit,
.edit:focus-visible {
  opacity: 1;
}

.people,
.chips {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-1);
}

.person {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  font-size: var(--font-size-sm);
}

.progress {
  display: inline-flex;
  align-items: center;
  gap: var(--space-2);
}

.progress progress {
  width: 4rem;
  height: 0.5rem;
  accent-color: var(--color-success-text);
}

.value {
  display: block;
  width: 100%;
  min-height: 24px;
  padding: 2px 4px;
  border: var(--border-width) solid transparent;
  border-radius: var(--radius-default);
  background: none;
  font: inherit;
  text-align: left;
  cursor: pointer;
}

.value:hover,
.value:focus-visible {
  border-color: var(--color-border-input);
}
</style>
