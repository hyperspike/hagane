<script setup lang="ts">
// Files hidden from agents (docs/design/agent-hidden-files.md): an org's
// patterns, or a repo's, which add to its org's. One gitignore pattern a
// line. An agent never sees these settings.
import { computed, ref, watch } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";

const props = defineProps<{ org: string; repo?: string }>();
const key = computed(() => (props.repo ? `${props.org}/${props.repo}` : props.org) + "#agent-hidden-paths");
const settings = useLoad(
  () => key.value,
  () =>
    props.repo
      ? call(api.GET("/repos/{owner}/{repo}/agent-hidden-paths", { params: { path: { owner: props.org, repo: props.repo } } }))
      : call(api.GET("/orgs/{org}/agent-hidden-paths", { params: { path: { org: props.org } } })),
);
const text = ref("");
watch(() => settings.data, (s) => s && (text.value = s.patterns.join("\n")), { immediate: true });
const busy = ref(false);
const error = ref("");
const saved = ref(false);
async function save() {
  const patterns = text.value.split("\n").map((l) => l.trimEnd()).filter((l) => l.trim() !== "");
  busy.value = true;
  error.value = "";
  saved.value = false;
  try {
    settings.data = props.repo
      ? await call(api.PUT("/repos/{owner}/{repo}/agent-hidden-paths", { params: { path: { owner: props.org, repo: props.repo } }, body: { patterns } }))
      : await call(api.PUT("/orgs/{org}/agent-hidden-paths", { params: { path: { org: props.org } }, body: { patterns } }));
    saved.value = true;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div class="stack">
    <div>
      <h2 class="h">Files hidden from agents</h2>
      <p class="secondary small intro">
        Agents don't see these files through the API or MCP: listings and diffs leave them out and say how many, and reading one is "not found".
        While {{ repo ? "this repository" : "a repository" }} hides any file, agents can't clone, fetch or download it, and can't push a change to a
        hidden file. People see everything as before.
      </p>
    </div>
    <ErrorState v-if="settings.error" :error="settings.error" />
    <Loading v-else-if="!settings.data" />
    <form v-else class="box" aria-label="Files hidden from agents" @submit.prevent="save()">
      <fieldset class="pad plain stack-sm" :disabled="busy">
        <div v-if="repo && settings.data.org_patterns?.length" class="field">
          <span class="label">From the organization</span>
          <pre class="mono small org">{{ settings.data.org_patterns.join("\n") }}</pre>
          <p class="small secondary">These apply here too. A "!" pattern below can't show a file they hide.</p>
        </div>
        <div class="field">
          <label for="ahp-patterns">{{ repo ? "This repository's patterns" : "Patterns for every repository" }}</label>
          <textarea id="ahp-patterns" v-model="text" class="input mono" rows="8" spellcheck="false" placeholder="secrets/&#10;*.pem&#10;deploy/prod/**" />
        </div>
        <p class="small secondary">
          One pattern a line, as in a .gitignore. Blank lines and lines starting with # are dropped. At most 200 patterns.
          <template v-if="settings.data.updated_by"> Last changed by {{ settings.data.updated_by }}.</template>
        </p>
        <div class="field-row">
          <button type="submit" class="btn btn-primary">Save</button>
          <span v-if="saved" class="small text-success" role="status">Saved.</span>
        </div>
        <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
      </fieldset>
    </form>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro {
  margin: var(--space-1) 0 0;
  max-width: 60ch;
}

.pad {
  padding: var(--space-3) var(--space-4);
}

.plain {
  margin: 0;
  border: 0;
  min-width: 0;
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.stack-sm p {
  margin: 0;
}

.org {
  margin: var(--space-1) 0;
  white-space: pre-wrap;
}
</style>
