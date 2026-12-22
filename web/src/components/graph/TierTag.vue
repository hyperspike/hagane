<script setup lang="ts">
// A review tier as a tag: low, medium or high, coloured by how closely the
// change needs reviewing.
defineProps<{ tier: "low" | "medium" | "high" }>();
const LABEL = { low: "Low", medium: "Medium", high: "High" } as const;
</script>

<template>
  <span class="tag tier" :class="tier">{{ LABEL[tier] }}</span>
</template>

<style scoped>
.tier.low {
  background: var(--color-state-open-bg);
  color: var(--color-state-open-text);
}

.tier.medium {
  background: transparent;
  color: var(--color-attention-text);
  box-shadow: inset 0 0 0 1px currentColor;
}

.tier.high {
  background: var(--color-danger-bg);
  color: #fff;
}
</style>
