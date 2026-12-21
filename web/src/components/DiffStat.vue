<script setup lang="ts">
// +12 -3 with a five-block bar, as on Forgejo's file headers.
import { computed } from "vue";

const props = defineProps<{ additions: number; deletions: number }>();
const blocks = computed(() => {
  const total = props.additions + props.deletions;
  if (total === 0) return { add: 0, del: 0 };
  const add = Math.round((props.additions / total) * 5);
  return { add, del: 5 - add };
});
</script>

<template>
  <span class="diff-stat" :aria-label="`${additions} additions, ${deletions} deletions`">
    <span class="add">+{{ additions }}</span>
    <span class="del">−{{ deletions }}</span>
    <span class="bar" aria-hidden="true">
      <span v-for="i in 5" :key="i" class="block" :class="i <= blocks.add ? 'a' : i <= blocks.add + blocks.del ? 'd' : ''" />
    </span>
  </span>
</template>

<style scoped>
.diff-stat {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: var(--font-size-sm);
  font-weight: var(--font-weight-semibold);
  white-space: nowrap;
}

.add {
  color: var(--color-diff-stat-add);
}

.del {
  color: var(--color-diff-stat-del);
}

.bar {
  display: inline-flex;
  gap: 1px;
}

.block {
  width: 8px;
  height: 8px;
  border-radius: 1px;
  background: var(--color-border-input);
}

.block.a {
  background: var(--color-diff-stat-add);
}

.block.d {
  background: var(--color-diff-stat-del);
}
</style>
