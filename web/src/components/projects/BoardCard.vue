<script setup lang="ts">
// One card of a board: where it is from, its title, labels, the view's
// fields and its assignees. Those who write move it by dragging it, or by
// its handle with Space and the arrow keys (the board's mover does both).
import type { ProjectItem } from "@/api/types";
import Avatar from "@/components/Avatar.vue";
import Icon from "@/components/Icon.vue";
import LabelChip from "@/components/LabelChip.vue";
import { cellText, itemTitle, type Column } from "@/lib/projects";
import ItemTitle from "./ItemTitle.vue";

defineProps<{ item: ProjectItem; canWrite: boolean; held: boolean; keys: boolean; shown: Column[]; showLabels: boolean }>();
const emit = defineEmits<{ open: []; grab: [e: KeyboardEvent]; dragstart: [e: DragEvent]; dragend: [] }>();
</script>

<template>
  <li class="card" :class="{ held }" :data-item="item.id" :draggable="canWrite ? 'true' : undefined" @dragstart="emit('dragstart', $event)" @dragend="emit('dragend')">
    <div class="card-top">
      <span v-if="item.content" class="where muted small">{{ item.content.repository.name }} #{{ item.content.number }}</span>
      <span v-else class="where muted small">Draft</span>
      <button
        v-if="canWrite"
        type="button"
        class="handle"
        :data-grab="item.id"
        :aria-label="`Move ${itemTitle(item)}`"
        :aria-pressed="held && keys ? 'true' : 'false'"
        @keydown="emit('grab', $event)"
      >
        <Icon name="grabber" />
      </button>
      <button type="button" class="handle" :aria-label="`Details of ${itemTitle(item)}`" @click="emit('open')"><Icon name="kebab-horizontal" /></button>
    </div>
    <ItemTitle :item="item" @open="emit('open')" />
    <div v-if="showLabels && item.content?.labels.length" class="chips">
      <LabelChip v-for="l in item.content.labels" :key="l.id" :name="l.name" :color="l.color" />
    </div>
    <dl v-if="shown.some((c) => cellText(item, c))" class="values small">
      <template v-for="c in shown" :key="c.key">
        <div v-if="cellText(item, c)">
          <dt class="muted">{{ c.name }}</dt>
          <dd>{{ cellText(item, c) }}</dd>
        </div>
      </template>
    </dl>
    <span v-if="item.content?.assignees.length" class="assignees">
      <Avatar v-for="a in item.content.assignees" :key="a.login" :name="a.login" :src="a.avatar_url" :size="20" :title="a.login" />
    </span>
  </li>
</template>

<style scoped>
.card {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
  padding: var(--space-2);
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
  background: var(--color-surface-box-body);
  font-size: var(--font-size-ui-sm);
}

.card[draggable="true"] {
  cursor: grab;
}

.card.held {
  border-style: dashed;
  border-color: var(--color-accent-border);
  opacity: 0.85;
}

.card-top {
  display: flex;
  align-items: center;
  gap: var(--space-1);
}

.where {
  flex: 1;
  min-width: 0;
}

.handle {
  display: inline-flex;
  padding: 2px;
  border: 0;
  border-radius: var(--radius-default);
  background: none;
  color: var(--color-text-muted);
  cursor: pointer;
}

.handle[aria-pressed="true"] {
  outline: 2px solid var(--color-accent-border);
  color: var(--color-text-strong);
}

.chips {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-1);
}

.values {
  margin: 0;
  display: flex;
  flex-wrap: wrap;
  gap: 2px var(--space-3);
}

.values div {
  display: flex;
  gap: 4px;
}

.values dd {
  margin: 0;
}

.assignees {
  display: flex;
  gap: 2px;
}
</style>
