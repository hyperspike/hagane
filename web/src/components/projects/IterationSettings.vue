<script setup lang="ts">
// An iteration field's settings: how long a new iteration is, when the
// first starts, and the iterations themselves, with their titles, dates
// and the breaks between them. Saving sends the whole list, the completed
// ones too: one left out goes, and its items lose their value.
import { computed, ref, watch } from "vue";
import type { ProjectField } from "@/api/types";
import Icon from "@/components/Icon.vue";
import { refusal, updateField, type ProjectAt } from "@/lib/projectCalls";
import { breaks, byStart, iterationLast, iterationState, nextIteration, shortDate, today, withBreak, withoutBreak, type IterationDraft } from "@/lib/projects";

const props = defineProps<{ at: ProjectAt; field: ProjectField; canWrite: boolean }>();
const emit = defineEmits<{ changed: [f: ProjectField] }>();
const on = today();

const unit = ref<"days" | "weeks">("weeks");
const length = ref(2);
const start = ref(on);
const list = ref<IterationDraft[]>([]);
function reset() {
  const c = props.field.configuration;
  const d = c?.duration ?? 14;
  unit.value = d % 7 === 0 ? "weeks" : "days";
  length.value = d % 7 === 0 ? d / 7 : d;
  start.value = c?.start_date ?? on;
  list.value = byStart([...(c?.completed_iterations ?? []), ...(c?.iterations ?? [])]).map((it) => ({ id: it.id, title: it.title, start_date: it.start_date, duration: it.duration }));
}
watch(() => props.field, reset, { immediate: true });
const days = computed(() => Math.max(1, Math.round(length.value)) * (unit.value === "weeks" ? 7 : 1));
const gaps = computed(() => breaks(list.value));
const gapBefore = (k: number) => gaps.value.find((g) => g.before === k);
const lost = computed(() => {
  const keep = new Set(list.value.map((it) => it.id).filter(Boolean));
  const c = props.field.configuration;
  return [...(c?.completed_iterations ?? []), ...(c?.iterations ?? [])].filter((it) => !keep.has(it.id));
});

const add = () => (list.value = [...byStart(list.value), nextIteration(list.value, days.value, start.value)]);
const remove = (k: number) => (list.value = list.value.filter((_, j) => j !== k));
const breakDays = ref(7);
const addBreak = (k: number) => (list.value = withBreak(list.value, k, Math.max(1, Math.round(breakDays.value))));
const removeBreak = (k: number) => (list.value = withoutBreak(list.value, k));
// Changing a start moves those after it by as much, so the breaks stay.
function moveStart(k: number, to: string) {
  const sorted = byStart(list.value);
  const was = sorted[k];
  if (!was || !to) return;
  const by = Math.round((Date.parse(to) - Date.parse(was.start_date)) / 86_400_000);
  list.value = withBreak(sorted, k, by);
}

const busy = ref(false);
const error = ref("");
const saved = ref(false);
async function save() {
  busy.value = true;
  error.value = "";
  saved.value = false;
  try {
    const f = await updateField(props.at, props.field.id, {
      configuration: {
        duration: days.value,
        start_date: start.value,
        iterations: byStart(list.value).map((it) => ({ ...(it.id ? { id: it.id } : {}), title: it.title.trim(), start_date: it.start_date, duration: it.duration })),
      },
    });
    emit("changed", f);
    saved.value = true;
  } catch (e) {
    error.value = refusal(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <form class="stack" @submit.prevent="save">
    <fieldset class="field-row settings" :disabled="!canWrite || busy">
      <label :for="`it-len-${field.id}`">A new iteration lasts</label>
      <input :id="`it-len-${field.id}`" v-model.number="length" class="input input-small num" type="number" min="1" :max="unit === 'weeks' ? 52 : 365" />
      <label :for="`it-unit-${field.id}`" class="sr-only">Unit</label>
      <select :id="`it-unit-${field.id}`" v-model="unit" class="input input-small">
        <option value="days">days</option>
        <option value="weeks">weeks</option>
      </select>
      <label :for="`it-start-${field.id}`">from</label>
      <input :id="`it-start-${field.id}`" v-model="start" class="input input-small" type="date" />
    </fieldset>
    <ol class="iterations">
      <template v-for="(it, k) in list" :key="it.id ?? `new-${k}`">
        <li v-if="gapBefore(k)" class="break small muted">
          <Icon name="clock" />A break of {{ gapBefore(k)!.days }} day{{ gapBefore(k)!.days === 1 ? "" : "s" }}
          <button v-if="canWrite" type="button" class="link-button" :disabled="busy" @click="removeBreak(k)">Take it out</button>
        </li>
        <li class="iteration">
          <label :for="`it-t-${field.id}-${k}`" class="sr-only">Title</label>
          <input :id="`it-t-${field.id}-${k}`" v-model="it.title" class="input input-small grow" maxlength="100" required :disabled="!canWrite || busy" />
          <label :for="`it-s-${field.id}-${k}`" class="sr-only">Starts</label>
          <input :id="`it-s-${field.id}-${k}`" :value="it.start_date" class="input input-small" type="date" :disabled="!canWrite || busy" @change="moveStart(k, ($event.target as HTMLInputElement).value)" />
          <label :for="`it-d-${field.id}-${k}`" class="sr-only">Days</label>
          <input :id="`it-d-${field.id}-${k}`" v-model.number="it.duration" class="input input-small num" type="number" min="1" max="365" :disabled="!canWrite || busy" />
          <span class="small muted dates">days, to {{ shortDate(iterationLast(it)) }}</span>
          <span class="tag tag-outline small">{{ { completed: "Completed", current: "Current", upcoming: "Upcoming" }[iterationState(it, on)] }}</span>
          <template v-if="canWrite">
            <button v-if="k > 0" type="button" class="btn btn-small" :disabled="busy" :aria-label="`Add a break of ${breakDays} days before ${it.title}`" @click="addBreak(k)">Break before</button>
            <button type="button" class="btn btn-small icon-btn" :disabled="busy" :aria-label="`Remove ${it.title}`" @click="remove(k)"><Icon name="x" /></button>
          </template>
        </li>
      </template>
    </ol>
    <div v-if="canWrite" class="field-row">
      <button type="button" class="btn btn-small" :disabled="busy || list.length >= 100" @click="add"><Icon name="plus" />Add an iteration</button>
      <label :for="`it-b-${field.id}`" class="small">A break is</label>
      <input :id="`it-b-${field.id}`" v-model.number="breakDays" class="input input-small num" type="number" min="1" max="365" />
      <span class="small">days</span>
    </div>
    <p v-if="lost.length" class="small text-attention" role="status">
      Saving takes away {{ lost.map((x) => x.title).join(", ") }}, and the items in {{ lost.length === 1 ? "it" : "them" }} lose their value.
    </p>
    <p v-if="error" class="text-danger small" role="alert">{{ error }}</p>
    <div v-if="canWrite" class="form-actions">
      <button type="submit" class="btn btn-small" :disabled="busy">Save the iterations</button>
      <button type="button" class="btn btn-small" :disabled="busy" @click="reset">Undo the changes</button>
      <span v-if="saved" class="small text-success" role="status">Saved.</span>
    </div>
  </form>
</template>

<style scoped>
.settings {
  margin: 0;
  padding: 0;
  border: 0;
}

.iterations {
  margin: 0;
  padding: 0;
  list-style: none;
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
}

.iteration {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

.break {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  padding-left: var(--space-3);
}

.grow {
  flex: 1;
  min-width: 10rem;
}

.num {
  width: 5rem;
}

.input-small {
  height: var(--control-height-small);
  padding: 0 8px;
}

.icon-btn {
  padding: 0 6px;
}

.link-button {
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-text-link);
  cursor: pointer;
}
</style>
