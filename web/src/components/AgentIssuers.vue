<script setup lang="ts">
// Enterprise settings › Workload identity › Agent platforms: the issuers
// of agent platforms (Claude Managed Agents, or another that signs
// workload authorization grants) whose agents the enterprise's orgs may
// bind (docs/design/wag.md §2.1). Keys are discovered from the issuer, or
// pasted for a self-hosted platform.
import { computed, reactive, ref } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { useEnterprise } from "@/lib/enterprise";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";

type Issuer = components["schemas"]["AgentIssuer"];
type JWKS = components["schemas"]["JWKS"];
const ANTHROPIC = "https://identity.anthropic.com/issuers/";
const { slug, can } = useEnterprise();
const read = computed(() => can("enterprise.agentissuers.read"));
const write = computed(() => can("enterprise.agentissuers.write"));
const path = computed(() => ({ enterprise: slug.value }));
const round = ref(0);
const issuers = useLoad(
  () => `${slug.value}#${round.value}#${read.value}`,
  () => (read.value ? call(api.GET("/enterprises/{enterprise}/agent-issuers", { params: { path: path.value } })) : Promise.resolve({ items: [] as Issuer[] })),
);

const adding = ref(false);
const form = reactive({ platform: "anthropic" as "anthropic" | "other", issuer: ANTHROPIC, tenant: "", source: "discover" as "discover" | "paste", jwks: "" });
const error = ref("");
const busy = ref(false);
function open() {
  error.value = "";
  Object.assign(form, { platform: "anthropic", issuer: ANTHROPIC, tenant: "", source: "discover", jwks: "" });
  adding.value = true;
}
function parseKeys(): JWKS {
  let b: unknown;
  try {
    b = JSON.parse(form.jwks);
  } catch {
    throw new Error("The keys aren't JSON.");
  }
  if (!b || typeof b !== "object" || !Array.isArray((b as JWKS).keys) || !(b as JWKS).keys.length) throw new Error("The keys need a keys array with at least one key.");
  return b as JWKS;
}
async function save() {
  error.value = "";
  busy.value = true;
  try {
    const body = {
      issuer: form.issuer.trim(),
      platform: form.platform,
      ...(form.platform === "other" && form.tenant.trim() ? { tenant: form.tenant.trim() } : {}),
      ...(form.source === "paste" ? { jwks: parseKeys() } : {}),
    };
    await call(api.POST("/enterprises/{enterprise}/agent-issuers", { params: { path: path.value }, body }));
    adding.value = false;
    round.value++;
  } catch (e) {
    error.value = e instanceof Error && !("status" in e) ? e.message : failure(e);
  } finally {
    busy.value = false;
  }
}
const listError = ref("");
async function remove(i: Issuer) {
  if (!confirm(`Stop trusting ${i.issuer}? Its agents' tokens stop working at once, and every agent and bot bound to one of them is unbound.`)) return;
  listError.value = "";
  try {
    await done(api.DELETE("/enterprises/{enterprise}/agent-issuers/{issuer_id}", { params: { path: { ...path.value, issuer_id: i.id } } }));
    round.value++;
  } catch (e) {
    listError.value = failure(e);
  }
}
</script>

<template>
  <section v-if="read" class="box" aria-labelledby="ai-h">
    <div class="box-header head">
      <h3 id="ai-h" class="hh">Agent platforms</h3>
      <button v-if="write && !adding" type="button" class="btn btn-small" @click="open"><Icon name="plus" />Trust a platform</button>
    </div>
    <p class="pad small secondary note">
      Issuers of agent platforms whose agents may call Hagane as themselves, by workload authorization grants: no token is stored on the platform. An org then binds
      each outside agent, or a workspace of them, to an agent or bot of its own.
    </p>
    <form v-if="adding" class="pad note" aria-label="Trust a platform" @submit.prevent="save">
      <fieldset class="stack-sm plain" :disabled="busy">
        <div class="field">
          <span class="label">Platform</span>
          <label class="choice"><input v-model="form.platform" type="radio" value="anthropic" @change="form.issuer = ANTHROPIC" /> Claude Managed Agents</label>
          <label class="choice"><input v-model="form.platform" type="radio" value="other" @change="form.issuer = 'https://'" /> Another platform, or a self-hosted one</label>
        </div>
        <div class="field">
          <label for="ai-iss">Issuer</label>
          <input id="ai-iss" v-model="form.issuer" type="url" class="input mono" required pattern="https://.*" maxlength="2048" autocomplete="off" spellcheck="false" />
          <p v-if="form.platform === 'anthropic'" class="help small secondary">
            Your organization's issuer from the Claude Console, such as <span class="mono">{{ ANTHROPIC }}iss_…</span>. Its tenant is its last part.
          </p>
          <p v-else class="help small secondary">The exact <span class="mono">iss</span> its grants carry.</p>
        </div>
        <div v-if="form.platform === 'other'" class="field">
          <label for="ai-tenant">Tenant</label>
          <input id="ai-tenant" v-model="form.tenant" class="input mono narrow-input" maxlength="255" autocomplete="off" spellcheck="false" placeholder="None" />
          <p class="help small secondary">For an issuer serving several customers: the <span class="mono">tenant</span> claim yours carry.</p>
        </div>
        <div class="field">
          <span class="label">Keys</span>
          <label class="choice"><input v-model="form.source" type="radio" value="discover" /> Discovered from the issuer, and refreshed</label>
          <label class="choice"><input v-model="form.source" type="radio" value="paste" /> Keys I paste (a self-hosted platform)</label>
        </div>
        <div v-if="form.source === 'paste'" class="field">
          <label for="ai-jwks">Keys</label>
          <textarea id="ai-jwks" v-model="form.jwks" class="input mono" rows="6" required spellcheck="false" placeholder='{"keys": [{"kty": "EC", "kid": "…", "use": "sig", …}]}' />
          <p class="help small secondary">A JWK set of public signing keys: ES256, ES384, ES512 or RS256.</p>
        </div>
        <p v-else class="small secondary">Fetched now from its <span class="mono">/.well-known/openid-configuration</span>, so it must answer.</p>
        <div class="field-row">
          <button type="submit" class="btn btn-primary">Trust platform</button>
          <button type="button" class="btn" @click="adding = false">Cancel</button>
        </div>
        <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
      </fieldset>
    </form>
    <p v-if="listError" class="pad text-danger" role="alert">{{ listError }}</p>
    <ErrorState v-if="issuers.error" :error="issuers.error" />
    <Loading v-else-if="!issuers.data" />
    <p v-else-if="!issuers.data.items.length" class="box-empty">None. Outside agents can't sign in.</p>
    <ul v-else class="list">
      <li v-for="i in issuers.data.items" :key="i.id" class="row">
        <Icon name="cpu" class="secondary" />
        <div class="grow">
          <p class="mono strong">{{ i.issuer }}</p>
          <p class="small secondary">
            {{ i.platform === "anthropic" ? "Claude Managed Agents" : "Another platform" }}<template v-if="i.tenant">, tenant <span class="mono">{{ i.tenant }}</span></template>;
            <template v-if="i.pasted">pasted keys</template>
            <template v-else>keys discovered<template v-if="i.refreshed_at">, refreshed <RelTime :at="i.refreshed_at" /></template></template>; trusted since
            <RelTime :at="i.created_at" />.
          </p>
          <p class="small">
            {{ i.keys.length }} {{ i.keys.length === 1 ? "key" : "keys" }}:
            <span v-for="(k, n) in i.keys" :key="k.kid" class="mono">{{ n ? ", " : "" }}{{ k.kid }} ({{ k.alg ? `${k.kty} ${k.alg}` : k.kty }})</span>
          </p>
          <p v-if="i.refresh_error" class="small text-danger">The last refresh failed: {{ i.refresh_error }}. The keys are as they were.</p>
        </div>
        <button v-if="write" type="button" class="btn btn-small btn-danger" :aria-label="`Stop trusting ${i.issuer}`" @click="remove(i)"><Icon name="trash" /></button>
      </li>
    </ul>
  </section>
</template>

<style scoped>
.head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-3);
}

.hh {
  margin: 0;
  font-size: var(--font-size-base);
}

.pad {
  padding: var(--space-4);
}

.note {
  margin: 0;
  border-bottom: var(--border-width) solid var(--color-border-subtle);
}

.plain {
  margin: 0;
  border: 0;
  padding: 0;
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

.label {
  font-weight: var(--font-weight-semibold);
}

.choice {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  font-weight: normal;
}

.narrow-input {
  max-width: 360px;
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.row {
  display: flex;
  align-items: flex-start;
  gap: var(--space-3);
  padding: var(--space-3) var(--space-4);
}

.row + .row {
  border-top: var(--border-width) solid var(--color-border-subtle);
}

.row p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}

.mono {
  word-break: break-all;
}
</style>
