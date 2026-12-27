<script setup lang="ts">
// The banner on every page while Hagane is in maintenance (lib/readonly.ts).
import { computed } from "vue";
import { bannerText } from "@/lib/maintenance";
import { maintenance } from "@/lib/readonly";

const text = computed(() => bannerText(maintenance));
</script>

<template>
  <div v-if="text" class="maintenance" role="status">
    <div class="inner">{{ text }}</div>
  </div>
</template>

<style scoped>
.maintenance {
  background: var(--color-surface-chrome);
  border-bottom: var(--border-width) solid var(--color-attention-text);
  color: var(--color-attention-text);
}

.inner {
  padding: 8px 16px;
  font-weight: 600;
}
</style>
