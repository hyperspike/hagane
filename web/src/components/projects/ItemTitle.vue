<script setup lang="ts">
// An item's title, wherever it is listed: an issue's or pull request's,
// with its state and where it is, linked to it; or a draft's, which opens
// the item's details.
import { computed } from "vue";
import type { ProjectItem } from "@/api/types";
import Icon from "@/components/Icon.vue";
import ConfidentialTag from "@/components/issues/ConfidentialTag.vue";
import type { IconName } from "@/icons.gen";
import { issueLink, pullLink } from "@/lib/links";

const props = defineProps<{ item: ProjectItem; where?: boolean }>();
defineEmits<{ open: [] }>();
const c = computed(() => props.item.content);
const icon = computed((): { name: IconName; cls: string; label: string } => {
  const i = c.value;
  if (!i) return { name: "note", cls: "muted", label: "Draft" };
  if (i.pull_request) {
    if (i.merged) return { name: "git-merge", cls: "merged", label: "Merged pull request" };
    if (i.state === "closed") return { name: "git-pull-request-closed", cls: "text-danger", label: "Closed pull request" };
    if (i.draft) return { name: "git-pull-request", cls: "muted", label: "Draft pull request" };
    return { name: "git-pull-request", cls: "text-success", label: "Open pull request" };
  }
  if (i.state === "open") return { name: "issue-opened", cls: "text-success", label: "Open issue" };
  if (i.state_reason === "not_planned" || i.state_reason === "duplicate") return { name: "skip", cls: "muted", label: "Closed as not planned" };
  return { name: "issue-closed", cls: "done", label: "Closed issue" };
});
const to = computed(() => {
  const i = c.value;
  if (!i) return undefined;
  const r = { owner: i.repository.owner, repo: i.repository.name };
  return i.pull_request ? pullLink(r, i.number) : issueLink(r, i.number);
});
</script>

<template>
  <span class="item-title">
    <Icon :name="icon.name" :class="icon.cls" :label="icon.label" />
    <span class="words">
      <RouterLink v-if="to" :to="to" class="title" draggable="false">{{ c!.title }}</RouterLink>
      <button v-else type="button" class="title draft" @click="$emit('open')">{{ item.draft?.title }}</button>
      <span v-if="where && c" class="muted small"> {{ c.repository.owner }}/{{ c.repository.name }}#{{ c.number }}</span>
      <ConfidentialTag v-if="c?.confidential" />
    </span>
  </span>
</template>

<style scoped>
.item-title {
  display: inline-flex;
  gap: var(--space-2);
  align-items: flex-start;
  min-width: 0;
}

.item-title > .icon {
  margin-top: 2px;
}

.words {
  min-width: 0;
  overflow-wrap: anywhere;
}

.title {
  color: var(--color-text-strong);
  font-weight: var(--font-weight-medium);
}

.draft {
  padding: 0;
  border: 0;
  background: none;
  font: inherit;
  text-align: left;
  cursor: pointer;
}

.draft:hover {
  text-decoration: underline;
}

.done {
  color: var(--color-text-secondary);
}

.merged {
  color: var(--color-text-link);
}
</style>
