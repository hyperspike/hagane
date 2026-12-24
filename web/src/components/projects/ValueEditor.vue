<script setup lang="ts">
// Edits one value by its field's kind: a select's option or an iteration
// from a list, else text, a number or a date. A list sets as soon as one
// is chosen; text sets on Enter or on leaving it, and Escape leaves it as
// it was.
import { onMounted, ref } from "vue";
import type { ProjectIteration } from "@/api/types";
import { iterationDates } from "@/lib/projects";

const props = defineProps<{
  kind: string;
  label: string;
  /** The editor's starting text: an option's or iteration's id, or the value. */
  value: string;
  options?: { id: string; name: string }[] | undefined;
  iterations?: ProjectIteration[] | undefined;
  completed?: ProjectIteration[] | undefined;
  disabled?: boolean | undefined;
  /** Take the focus when shown, as a cell's editor does. */
  focus?: boolean | undefined;
}>();
const emit = defineEmits<{ set: [raw: string]; cancel: [] }>();
const draft = ref(props.value);
const el = ref<HTMLInputElement | HTMLSelectElement>();
onMounted(() => props.focus && el.value?.focus());
// A choice is sent once: a select's change and then its blur don't send it twice.
let sent = props.value;
function set() {
  if (draft.value === sent) return emit("cancel");
  sent = draft.value;
  emit("set", draft.value);
}
function cancel() {
  draft.value = sent = props.value;
  emit("cancel");
}
</script>

<template>
  <select
    v-if="kind === 'single_select' || kind === 'iteration'"
    ref="el"
    v-model="draft"
    class="input input-small editor"
    :aria-label="label"
    :disabled="disabled"
    @change="set"
    @blur="set"
    @keydown.escape.prevent="cancel"
  >
    <option value="">None</option>
    <template v-if="kind === 'single_select'">
      <option v-for="o in options" :key="o.id" :value="o.id">{{ o.name }}</option>
    </template>
    <template v-else>
      <option v-for="it in iterations" :key="it.id" :value="it.id">{{ it.title }} ({{ iterationDates(it) }})</option>
      <optgroup v-if="completed?.length" label="Completed">
        <option v-for="it in completed" :key="it.id" :value="it.id">{{ it.title }} ({{ iterationDates(it) }})</option>
      </optgroup>
    </template>
  </select>
  <input
    v-else
    ref="el"
    v-model="draft"
    class="input input-small editor"
    :aria-label="label"
    :type="kind === 'number' ? 'number' : kind === 'date' ? 'date' : 'text'"
    :step="kind === 'number' ? 'any' : undefined"
    maxlength="1024"
    autocomplete="off"
    :disabled="disabled"
    @keydown.enter.prevent="set"
    @keydown.escape.prevent="cancel"
    @blur="set"
  />
</template>

<style scoped>
.editor {
  width: 100%;
  min-width: 8rem;
}

.input-small {
  height: var(--control-height-small);
  padding: 0 8px;
}
</style>
