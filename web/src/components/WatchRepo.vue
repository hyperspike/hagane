<script setup lang="ts">
// What of a repo you're told of: for its header.
import { ref, watch } from "vue";
import { api } from "@/api/client";
import type { RepoRef } from "@/lib/links";
import { call } from "@/lib/load";
import { callSettled, failure } from "@/lib/mutate";

type Level = "participating" | "watching" | "releases" | "ignored";
const props = defineProps<{ repo: RepoRef }>();
const level = ref<Level>();
const busy = ref(false);
const error = ref("");
const key = () => `${props.repo.owner}/${props.repo.repo}`;
watch(
  key,
  async (k) => {
    level.value = undefined;
    try {
      const s = await call(api.GET("/repos/{owner}/{repo}/subscription", { params: { path: props.repo } }));
      if (k === key()) level.value = s.level;
    } catch {
      // No control, then.
    }
  },
  { immediate: true },
);
async function set(e: Event) {
  const el = e.target as HTMLSelectElement;
  busy.value = true;
  error.value = "";
  try {
    level.value = (await callSettled(api.PUT("/repos/{owner}/{repo}/subscription", { params: { path: props.repo }, body: { level: el.value as Level } }))).level;
  } catch (x) {
    error.value = failure(x);
    el.value = level.value ?? "participating";
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <span v-if="level">
    <label for="watch-repo" class="sr-only">Notifications from this repository</label>
    <select id="watch-repo" class="input input-small" :value="level" :disabled="busy" title="Notifications from this repository" @change="set">
      <option value="participating">Not watching</option>
      <option value="watching">Watching</option>
      <option value="releases">Releases only</option>
      <option value="ignored">Ignoring</option>
    </select>
    <span v-if="error" class="small text-danger" role="alert">{{ error }}</span>
  </span>
</template>
