<script setup lang="ts">
// A branch with no code graph yet (getGraph* 404 graph_not_built).
import Icon from "@/components/Icon.vue";

defineProps<{ branch: string }>();
</script>

<template>
  <div class="box box-empty empty" role="status">
    <Icon name="graph" :size="24" />
    <h2>No code graph for {{ branch }} yet</h2>
    <p>Hagane builds a branch's graph from what is pushed to it, so a branch has none until its first build.</p>
  </div>
</template>

<style scoped>
.empty {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: var(--space-2);
}

.empty h2 {
  margin: 0;
  color: var(--color-text-strong);
  font-size: var(--font-size-h);
}

.empty p {
  max-width: 52ch;
  margin: 0;
}
</style>
