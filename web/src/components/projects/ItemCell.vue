<script setup lang="ts">
// One cell of a project's table: the issue's own data, a field's value,
// or an issue field's. A field's cell, and an issue field's that the owner
// defines, is edited in place by those who may: Enter or a click opens
// the editor. The API says no when the person may not change the issue.
import { computed, ref } from "vue";
import type { ProjectItem } from "@/api/types";
import Avatar from "@/components/Avatar.vue";
import Icon from "@/components/Icon.vue";
import LabelChip from "@/components/LabelChip.vue";
import { issueLink, pullLink } from "@/lib/links";
import { splitName } from "@/lib/refs";
import { COLORS } from "@/lib/planning";
import { cellText, editText, itemTitle, valueOf, type Column, type IssueFieldDef } from "@/lib/projects";
import ItemTitle from "./ItemTitle.vue";
import ValueEditor from "./ValueEditor.vue";

const props = defineProps<{ item: ProjectItem; column: Column; canWrite: boolean; busy: boolean; issueDefs: IssueFieldDef[] }>();
const emit = defineEmits<{ set: [raw: string]; open: [] }>();
const editing = ref(false);
const c = computed(() => props.item.content);

const def = computed(() => (props.column.kind === "issue_field" ? props.issueDefs.find((f) => f.id === (props.column as { issueField: { id: string } }).issueField.id) : undefined));
// An issue field is the issue's: a draft has none, and a field the owner doesn't define can't be set from here.
const editable = computed(() => props.canWrite && (props.column.kind === "field" || (props.column.kind === "issue_field" && !!c.value && !!def.value)));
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
    <template v-if="column.kind === 'builtin'">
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
  min-width: 0;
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
