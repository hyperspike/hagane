<script setup lang="ts">
// A label as a coloured chip; a scoped one (kind/bug) shows its scope
// lighter. With to, a link (the issue list filtered by it).
import { computed } from "vue";
import type { RouteLocationRaw } from "vue-router";
import { labelText, scopeOf } from "@/lib/labels";

const props = defineProps<{ name: string; color: string; description?: string; to?: RouteLocationRaw }>();
const style = computed(() => ({ background: props.color, color: labelText(props.color) }));
const scope = computed(() => scopeOf(props.name));
const rest = computed(() => (scope.value ? props.name.slice(scope.value.length + 1) : props.name));
</script>

<template>
  <component :is="to ? 'RouterLink' : 'span'" :to="to" class="label-chip" :style="style" :title="description || undefined">
    <span v-if="scope" class="scope">{{ scope }}/</span>{{ rest }}
  </component>
</template>

<style scoped>
.label-chip {
  display: inline-flex;
  align-items: center;
  height: 20px;
  padding: 0 8px;
  border-radius: 10px;
  font-size: var(--font-size-sm);
  font-weight: var(--font-weight-medium);
  line-height: 20px;
  white-space: nowrap;
  text-decoration: none;
}

a.label-chip:hover {
  text-decoration: underline;
}

.scope {
  opacity: 0.85;
  font-weight: var(--font-weight-regular);
}
</style>
