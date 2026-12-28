<script setup lang="ts">
// A snippet of more than one line, such as a POM's, to copy.
import { ref } from "vue";
import Icon from "./Icon.vue";

const props = defineProps<{ label: string; text: string }>();
const copied = ref(false);
async function copy() {
  await navigator.clipboard.writeText(props.text);
  copied.value = true;
  setTimeout(() => (copied.value = false), 2000);
}
</script>

<template>
  <div class="block">
    <div class="head">
      <span class="small secondary">{{ label }}</span>
      <button type="button" class="btn btn-small" :aria-label="`Copy: ${label}`" @click="copy"><Icon name="copy" />{{ copied ? "Copied" : "Copy" }}</button>
    </div>
    <pre class="mono small code" tabindex="0" :aria-label="label">{{ text }}</pre>
  </div>
</template>

<style scoped>
.block {
  display: grid;
  gap: var(--space-1);
}

.head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-2);
}

.code {
  margin: 0;
  padding: var(--space-2) var(--space-3);
  overflow-x: auto;
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
  background: var(--color-surface-inset);
}
</style>
