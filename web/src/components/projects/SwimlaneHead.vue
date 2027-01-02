<script setup lang="ts">
// A swimlane's header, on a board or a roadmap: a button that folds the
// lane away and opens it again, its name and its count (none while the
// count isn't known: lanes of the cards loaded, with more to load).
import Icon from "@/components/Icon.vue";

defineProps<{ id: string; name: string; total: number | null; folded: boolean; color?: string | undefined; note?: string | undefined; controls?: string | undefined }>();
const emit = defineEmits<{ toggle: [] }>();
</script>

<template>
  <div class="lane-head">
    <button type="button" class="fold" :aria-expanded="!folded" :aria-controls="controls" @click="emit('toggle')">
      <Icon :name="folded ? 'chevron-right' : 'chevron-down'" />
      <span v-if="color" class="dot" :style="{ background: color }" aria-hidden="true" />
      <span :id="id" class="lane-name">{{ name }}</span>
    </button>
    <span v-if="total !== null" class="counter" :aria-label="`${total} items`">{{ total }}</span>
    <span v-if="note" class="small muted">{{ note }}</span>
  </div>
</template>

<style scoped>
.lane-head {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  padding: var(--space-1) var(--space-2);
}

.fold {
  display: inline-flex;
  align-items: center;
  gap: var(--space-1);
  padding: 2px 4px;
  border: 0;
  border-radius: var(--radius-default);
  background: none;
  color: var(--color-text-strong);
  font: inherit;
  cursor: pointer;
}

.lane-name {
  font-size: var(--font-size-ui-sm);
  font-weight: var(--font-weight-semibold);
}

.dot {
  flex: none;
  width: 12px;
  height: 12px;
  border-radius: 50%;
}
</style>
