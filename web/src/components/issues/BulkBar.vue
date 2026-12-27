<script setup lang="ts">
// The bar over a repo's issue list once issues are ticked: close or reopen
// them, add or remove a label, or set the milestone, in one request. All
// change or none do.
import { ref, watch } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import { call } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { useRepo } from "@/lib/repo";

const props = defineProps<{ numbers: number[] }>();
const emit = defineEmits<{ done: []; clear: [] }>();
const { ref: repoRef } = useRepo();
type Label = components["schemas"]["Label"];
type Milestone = components["schemas"]["Milestone"];
const labels = ref<Label[]>([]);
const milestones = ref<Milestone[]>([]);
const busy = ref(false);
const error = ref("");
watch(
  repoRef,
  async (r) => {
    try {
      const [ls, ms] = await Promise.all([
        call(api.GET("/repos/{owner}/{repo}/labels", { params: { path: r, query: { limit: 100 } } })),
        call(api.GET("/repos/{owner}/{repo}/milestones", { params: { path: r, query: { state: "open", limit: 50 } } })),
      ]);
      labels.value = ls.items;
      milestones.value = ms.items;
    } catch {
      labels.value = [];
      milestones.value = [];
    }
  },
  { immediate: true },
);

type Change = Omit<components["schemas"]["BulkUpdateIssues"], "numbers">;
async function apply(change: Change) {
  busy.value = true;
  error.value = "";
  try {
    await call(api.POST("/repos/{owner}/{repo}/issues/bulk", { params: { path: repoRef.value }, body: { numbers: props.numbers, ...change } }));
    emit("done");
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
function pick(e: Event, f: (v: string) => Change) {
  const el = e.target as HTMLSelectElement;
  const v = el.value;
  el.value = "";
  if (v) void apply(f(v));
}
</script>

<template>
  <div class="bulk" role="toolbar" :aria-label="`${numbers.length} selected`">
    <strong>{{ numbers.length }} selected</strong>
    <button type="button" class="btn btn-small" :disabled="busy" @click="apply({ state: 'closed' })">Close</button>
    <button type="button" class="btn btn-small" :disabled="busy" @click="apply({ state: 'open' })">Reopen</button>
    <select class="input input-small" aria-label="Add a label" :disabled="busy || !labels.length" @change="pick($event, (v) => ({ add_labels: [v] }))">
      <option value="">Add label…</option>
      <option v-for="l in labels" :key="l.id" :value="l.name">{{ l.name }}</option>
    </select>
    <select class="input input-small" aria-label="Remove a label" :disabled="busy || !labels.length" @change="pick($event, (v) => ({ remove_labels: [v] }))">
      <option value="">Remove label…</option>
      <option v-for="l in labels" :key="l.id" :value="l.name">{{ l.name }}</option>
    </select>
    <select class="input input-small" aria-label="Set the milestone" :disabled="busy" @change="pick($event, (v) => (v === '-' ? { clear_milestone: true } : { milestone: v }))">
      <option value="">Milestone…</option>
      <option value="-">No milestone</option>
      <option v-for="m in milestones" :key="m.id" :value="m.id">{{ m.title }}</option>
    </select>
    <button type="button" class="btn btn-small btn-invisible" @click="emit('clear')">Clear selection</button>
    <span v-if="error" role="alert" class="text-danger small">{{ error }}</span>
  </div>
</template>

<style scoped>
.bulk {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

.input-small {
  height: var(--control-height-small);
  padding: 0 8px;
}
</style>
