<script setup lang="ts">
// An issue's estimate and the time spent on it (D10), in its sidebar:
// triagers set and log them here, or with /estimate and /spend lines in
// a comment.
import { computed, onBeforeUnmount, ref, watch } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import { call } from "@/lib/load";
import { failure } from "@/lib/mutate";
import type { Thread } from "@/lib/thread";
import { formatMinutes, parseMinutes } from "@/lib/duration";

type IssueTime = components["schemas"]["IssueTime"];
const props = defineProps<{ t: Thread }>();
const at = computed(() => props.t.at);
const triage = computed(() => !!props.t.issue.data?.viewer_can.triage);
const time = ref<IssueTime | null>(null);
const error = ref("");
const busy = ref(false);
const input = ref("");
const mode = ref<"" | "estimate" | "spend">("");

const path = () => ({ params: { path: { owner: at.value.owner, repo: at.value.repo, number: at.value.number } } });
async function load() {
  time.value = await call(api.GET("/repos/{owner}/{repo}/issues/{number}/time", path()));
}
watch(at, () => void load().catch(() => (time.value = null)), { immediate: true });
// A comment's /spend changes it: read again after each write.
props.t.also.push(load);
onBeforeUnmount(() => {
  const k = props.t.also.indexOf(load);
  if (k >= 0) props.t.also.splice(k, 1);
});

async function save() {
  const n = input.value.trim() === "0" && mode.value === "estimate" ? 0 : parseMinutes(input.value);
  if (n === null) {
    error.value = "Write it as 1d 2h 30m: w, d (8 h), h and m.";
    return;
  }
  busy.value = true;
  error.value = "";
  try {
    time.value =
      mode.value === "estimate"
        ? await call(api.PUT("/repos/{owner}/{repo}/issues/{number}/time/estimate", { ...path(), body: { minutes: n } }))
        : await call(api.POST("/repos/{owner}/{repo}/issues/{number}/time/entries", { ...path(), body: { minutes: n } }));
    mode.value = "";
    input.value = "";
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const pct = computed(() => {
  const e = time.value?.estimate_minutes;
  return e ? Math.min(100, Math.round((100 * (time.value?.spent_minutes ?? 0)) / e)) : 0;
});
</script>

<template>
  <section v-if="time && (triage || time.estimate_minutes || time.spent_minutes)" class="side-section" aria-labelledby="s-time">
    <div class="side-head"><h2 id="s-time" class="h2">Time</h2></div>
    <p class="small">
      <template v-if="time.estimate_minutes">{{ formatMinutes(time.spent_minutes) }} of {{ formatMinutes(time.estimate_minutes) }} estimated</template>
      <template v-else-if="time.spent_minutes">{{ formatMinutes(time.spent_minutes) }} spent, no estimate</template>
      <template v-else><span class="muted">No estimate or time spent</span></template>
    </p>
    <div
      v-if="time.estimate_minutes"
      class="bar"
      role="meter"
      :aria-valuenow="time.spent_minutes"
      aria-valuemin="0"
      :aria-valuemax="time.estimate_minutes"
      aria-label="Time spent of the estimate"
    >
      <span :style="{ width: pct + '%' }" :class="{ over: time.spent_minutes > time.estimate_minutes }" />
    </div>
    <div v-if="triage" class="actions">
      <button type="button" class="link-button small" :aria-expanded="mode === 'estimate'" @click="mode = mode === 'estimate' ? '' : 'estimate'">Estimate</button>
      <button type="button" class="link-button small" :aria-expanded="mode === 'spend'" @click="mode = mode === 'spend' ? '' : 'spend'">Log time</button>
    </div>
    <form v-if="mode" class="log" @submit.prevent="save">
      <label class="sr-only" for="time-in">{{ mode === "estimate" ? "Estimate (0 removes it)" : "Time spent (-1h takes it back)" }}</label>
      <input id="time-in" v-model="input" class="input input-small" :placeholder="mode === 'estimate' ? '2d, or 0' : '1h 30m'" required />
      <button type="submit" class="btn btn-small" :disabled="busy">Save</button>
    </form>
    <p v-if="error" class="small text-danger" role="alert">{{ error }}</p>
  </section>
</template>

<style scoped>
.bar {
  height: 6px;
  border-radius: 3px;
  background: var(--color-border-default);
  overflow: hidden;
}

.bar span {
  display: block;
  height: 100%;
  background: var(--color-accent-fg);
}

.bar span.over {
  background: var(--color-danger-fg);
}

.actions,
.log {
  display: flex;
  gap: var(--space-2);
  margin-top: var(--space-2);
}
</style>
