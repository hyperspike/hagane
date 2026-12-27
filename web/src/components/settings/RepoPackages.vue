<script setup lang="ts">
// The repo's packages (getPackageSettings, setPackageSettings): how much
// they take, which of their tags can't be moved, and what goes by itself
// (its own retention rules, or its org's default). For its admins.
import { ref, watch } from "vue";
import { api } from "@/api/client";
import { bytes } from "@/lib/format";
import { call, useLoad } from "@/lib/load";
import { callSettled, failure } from "@/lib/mutate";
import RetentionFields from "@/components/settings/RetentionFields.vue";
import { patternsIn, type TagRule } from "@/lib/packages";
import { useRepo } from "@/lib/repo";

const { ref: repoRef } = useRepo();
const settings = useLoad(
  () => [repoRef.value],
  () => call(api.GET("/repos/{owner}/{repo}/packages/settings", { params: { path: repoRef.value } })),
);
type Retention = { untagged_days?: number; tags?: TagRule[] };
const text = ref("");
const own = ref(false);
const rules = ref<Retention>({});
const rulesError = ref("");
watch(
  () => settings.data,
  (s) => {
    if (!s) return;
    text.value = s.immutable_tags.join("\n");
    own.value = s.retention_from === "repo";
    rules.value = own.value ? s.retention : {};
  },
  { immediate: true },
);
function changed(v: Retention, err: string) {
  rules.value = v;
  rulesError.value = err;
}
const busy = ref(false);
const status = ref("");
const error = ref("");
async function save() {
  busy.value = true;
  status.value = error.value = "";
  try {
    const body = own.value
      ? { immutable_tags: patternsIn(text.value), retention_from: "repo" as const, retention: rules.value }
      : { immutable_tags: patternsIn(text.value), retention_from: "org" as const };
    settings.data = await callSettled(api.PUT("/repos/{owner}/{repo}/packages/settings", { params: { path: repoRef.value }, body }));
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
      <fieldset class="field">
        <legend class="strong">Retention</legend>
        <label class="check"><input v-model="own" type="radio" name="retention" :value="false" /> Follow the organization's default</label>
        <p v-if="!own" class="help">
          <template v-if="settings.data.retention_from === 'org'">
            Untagged versions go after {{ settings.data.retention.untagged_days ? `${settings.data.retention.untagged_days} days` : "never" }};
            {{ settings.data.retention.tags?.length ? `${settings.data.retention.tags.length} tag rule(s)` : "no tag rules" }}.
          </template>
          <template v-else>The organization has none, so nothing is deleted by itself.</template>
        </p>
        <label class="check"><input v-model="own" type="radio" name="retention" :value="true" /> Rules of its own</label>
        <RetentionFields v-if="own" id="repo-retention" :value="settings.data.retention_from === 'repo' ? settings.data.retention : {}" @change="changed" />
        <span class="help">Applied hourly to what's there already. A legal hold keeps everything; each deletion is in the audit log.</span>
      </fieldset>
      <div class="form-actions">
        <button type="submit" class="btn btn-primary" :disabled="busy || (own && !!rulesError)">{{ busy ? "Saving…" : "Save" }}</button>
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
