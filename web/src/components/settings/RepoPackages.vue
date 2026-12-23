<script setup lang="ts">
// The repo's packages (getPackageSettings, setPackageSettings): how much
// they take, and which of their tags can't be moved. For its admins.
import { ref, watch } from "vue";
import { api } from "@/api/client";
import { bytes } from "@/lib/format";
import { call, useLoad } from "@/lib/load";
import { callSettled, failure } from "@/lib/mutate";
import { patternsIn } from "@/lib/packages";
import { useRepo } from "@/lib/repo";

const { ref: repoRef } = useRepo();
const settings = useLoad(
  () => [repoRef.value],
  () => call(api.GET("/repos/{owner}/{repo}/packages/settings", { params: { path: repoRef.value } })),
);
const text = ref("");
watch(
  () => settings.data,
  (s) => s && (text.value = s.immutable_tags.join("\n")),
  { immediate: true },
);
const busy = ref(false);
const status = ref("");
const error = ref("");
async function save() {
  busy.value = true;
  status.value = error.value = "";
  try {
    settings.data = await callSettled(api.PUT("/repos/{owner}/{repo}/packages/settings", { params: { path: repoRef.value }, body: { immutable_tags: patternsIn(text.value) } }));
    status.value = "Saved.";
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <section class="box" aria-labelledby="package-settings-h">
    <header class="box-header"><h2 id="package-settings-h" class="h-section">Packages</h2></header>
    <p v-if="settings.error" class="box-body text-danger" role="alert">{{ failure(settings.error) }}</p>
    <p v-else-if="!settings.data" class="box-body muted">Loading…</p>
    <form v-else class="form" @submit.prevent="save">
      <p class="secondary use">{{ bytes(settings.data.used) }} of {{ bytes(settings.data.quota) }} used.</p>
      <div class="field">
        <label for="immutable-tags" class="strong">Immutable tags</label>
        <textarea id="immutable-tags" v-model="text" class="input mono" rows="3" placeholder="v*" aria-describedby="immutable-help" />
        <span id="immutable-help" class="help">
          One pattern a line: <span class="mono">*</span> is any characters, <span class="mono">?</span> is one. A tag that matches can be made, but not moved to another
          version, by anyone. Those who may delete packages can delete it.
        </span>
      </div>
      <div class="form-actions">
        <button type="submit" class="btn btn-primary" :disabled="busy">{{ busy ? "Saving…" : "Save" }}</button>
        <span v-if="status" class="text-success" role="status">{{ status }}</span>
        <span v-if="error" class="text-danger" role="alert">{{ error }}</span>
      </div>
    </form>
  </section>
</template>

<style scoped>
.use {
  margin: 0;
}
</style>
