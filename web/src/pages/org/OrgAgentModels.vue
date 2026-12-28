<script setup lang="ts">
// Org settings › Agent models: which models and providers the org's agent
// tasks may use (00450, docs/design/agent-models.md). For the org's
// owners. An agent's own narrowing is on its page (Agents).
import { ref, watch } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { modelsInput, parseModels } from "@/lib/agenttasks";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { useOrg } from "@/lib/org";

const { login: org, can } = useOrg();
const models = useLoad(org, () => call(api.GET("/orgs/{org}/agent-models", { params: { path: { org: org.value } } })));
const text = ref("");
watch(() => models.data, (m) => m && (text.value = modelsInput(m.models)), { immediate: true });
const busy = ref(false);
const error = ref("");
const saved = ref(false);
async function save() {
  busy.value = true;
  error.value = "";
  saved.value = false;
  try {
    models.data = await call(api.PUT("/orgs/{org}/agent-models", { params: { path: { org: org.value } }, body: { models: parseModels(text.value) } }));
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
      <h2 class="h">Agent models</h2>
      <p class="secondary small intro">
        The models the org's agent tasks may use, and from which providers. A task that reports using another is ended, and its token revoked. Its jobs are told the list, in
        <code>HAGANE_ALLOWED_MODELS</code> and their OIDC tokens, so a model gateway refuses the rest. Empty allows every model.
      </p>
    </div>
    <ErrorState v-if="models.error" :error="models.error" />
    <Loading v-else-if="!models.data" />
    <form v-else class="box" aria-label="The org's model allowlist" @submit.prevent="save">
      <fieldset class="pad plain stack-sm" :disabled="busy || !can('org.agentmodels.write')">
        <div class="field">
          <label for="am-models">Models, one a line</label>
          <textarea
            id="am-models"
            v-model="text"
            class="input mono"
            rows="8"
            spellcheck="false"
            autocomplete="off"
            placeholder="Every model"
            aria-describedby="am-help"
          />
          <span id="am-help" class="help">
            <code>provider/model</code>, where the provider is <code>anthropic</code>, <code>bedrock</code>, <code>vertex</code>, <code>foundry</code>, <code>openai</code> or <code>azure</code>
            (or <code>*</code> for any), and <code>*</code> in a model matches anything: <code>anthropic/claude-*</code>, <code>bedrock/claude-sonnet-4-5*</code>. Bedrock's and
            Vertex's own IDs are matched without their prefixes and versions.
          </span>
        </div>
        <p v-if="models.data.updated_at" class="small secondary">Last set <RelTime :at="models.data.updated_at" />.</p>
        <div v-if="can('org.agentmodels.write')" class="field-row">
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
  max-width: 70ch;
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
</style>
