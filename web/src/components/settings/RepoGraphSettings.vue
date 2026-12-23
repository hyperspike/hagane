<script setup lang="ts">
// The repo's code graph settings (getGraphSettings, updateGraphSettings):
// whether Hagane fetches its public dependencies into the dependency
// graphs, and whether uploaded style findings are kept. For the repo's
// admins; a server without a graph database shows nothing.
import { computed, reactive, ref, watch } from "vue";
import { api } from "@/api/client";
import type { GraphSettings } from "@/api/types";
import { ApiError, call, useLoad } from "@/lib/load";
import { orgSettingsLink } from "@/lib/links";
import { failure } from "@/lib/mutate";
import { useRepo } from "@/lib/repo";

const { ref: repoRef, repo } = useRepo();
// Packages the org keeps private are listed in its settings, by its owners.
const isOrg = computed(() => repo.data?.owner.kind === "org");
const settings = useLoad(
  () => [repoRef.value],
  () => call(api.GET("/repos/{owner}/{repo}/graph/settings", { params: { path: repoRef.value } })),
);
const unavailable = computed(() => settings.error instanceof ApiError && settings.error.status === 503);
const form = reactive<GraphSettings>({ fetch_dependencies: false, style_findings: false });
watch(
  () => settings.data,
  (s) => s && Object.assign(form, s),
  { immediate: true },
);
// Turning style findings off deletes those stored: said before saving.
const dropsStyle = computed(() => !!settings.data?.style_findings && !form.style_findings);
const busy = ref(false);
const status = ref("");
const error = ref("");

async function save() {
  const was = settings.data!;
  const body: Partial<GraphSettings> = {};
  if (form.fetch_dependencies !== was.fetch_dependencies) body.fetch_dependencies = form.fetch_dependencies;
  if (form.style_findings !== was.style_findings) body.style_findings = form.style_findings;
  if (!Object.keys(body).length) {
    status.value = "Nothing to save.";
    return;
  }
  busy.value = true;
  status.value = error.value = "";
  try {
    settings.data = await call(api.PATCH("/repos/{owner}/{repo}/graph/settings", { params: { path: repoRef.value }, body }));
    status.value = "Saved.";
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <section v-if="!unavailable" class="box" aria-labelledby="graph-settings-h">
    <header class="box-header"><h2 id="graph-settings-h" class="h-section">Code graph</h2></header>
    <p v-if="settings.error" class="box-body text-danger" role="alert">{{ failure(settings.error) }}</p>
    <p v-else-if="!settings.data" class="box-body muted">Loading…</p>
    <form v-else class="form" @submit.prevent="save">
      <label class="choice">
        <input v-model="form.fetch_dependencies" type="checkbox" aria-describedby="g-fetch-help" />
        <span>
          <span class="strong">Fetch dependencies</span>
          <span id="g-fetch-help" class="help">
            Hagane fetches the public packages this repository's code uses, at the versions its manifests and lockfiles pin, so the graph reaches into them for
            upgrade impact and advisories. Their names are sent to the public registries: list the organization's private packages
            <RouterLink v-if="isOrg" :to="orgSettingsLink(repoRef.owner, 'code-graph')">in its settings</RouterLink><template v-else>in its settings</template> first. Turning
            this off stops new fetches; what was fetched stays until no graph uses it.
          </span>
        </span>
      </label>
      <label class="choice">
        <input v-model="form.style_findings" type="checkbox" aria-describedby="g-style-help" />
        <span>
          <span class="strong">Keep style findings</span>
          <span id="g-style-help" class="help">Uploaded findings in the style category are stored with the rest. Without this they're dropped, since lint is noisy.</span>
        </span>
      </label>
      <p v-if="dropsStyle" class="text-danger small" role="status">Saving deletes the style findings already stored.</p>
      <div class="form-actions">
        <button type="submit" class="btn btn-primary" :disabled="busy">{{ busy ? "Saving…" : "Save" }}</button>
        <span v-if="status" class="text-success" role="status">{{ status }}</span>
        <span v-if="error" class="text-danger" role="alert">{{ error }}</span>
      </div>
    </form>
  </section>
</template>
