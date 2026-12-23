<script setup lang="ts">
// A command or an address, to copy.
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
  <div class="line">
    <input :value="text" class="input mono small" readonly :aria-label="label" @focus="($event.target as HTMLInputElement).select()" />
    <button type="button" class="btn btn-small" :aria-label="`Copy: ${label}`" @click="copy"><Icon name="copy" />{{ copied ? "Copied" : "Copy" }}</button>
  </div>
</template>

<style scoped>
.line {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.input {
  flex: 1;
  min-width: 0;
}
</style>
