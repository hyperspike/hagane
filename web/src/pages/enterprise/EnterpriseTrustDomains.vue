<script setup lang="ts">
// Enterprise settings › Workload identity: SPIFFE trust domains whose
// JWT-SVIDs Hagane accepts as bearer tokens, for bots bound to a SPIFFE
// ID in the domain. Keys come from a bundle endpoint (refreshed) or a
// pasted bundle. Below them, the agent platforms whose outside agents
// may sign in (AgentIssuers).
import { computed, reactive, ref } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import AgentIssuers from "@/components/AgentIssuers.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { useEnterprise } from "@/lib/enterprise";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";

type Domain = components["schemas"]["TrustDomain"];
type JWKS = components["schemas"]["JWKS"];
const { slug, can } = useEnterprise();
const write = computed(() => can("enterprise.spiffe.write"));
const path = computed(() => ({ enterprise: slug.value }));
const round = ref(0);
const domains = useLoad(
  () => `${slug.value}#${round.value}`,
  () => call(api.GET("/enterprises/{enterprise}/trust-domains", { params: { path: path.value } })),
);

// New, or new keys for one ("" for new).
const editing = ref<string | null>(null);
const form = reactive({ name: "", source: "endpoint" as "endpoint" | "bundle", endpoint: "https://", bundle: "" });
const error = ref("");
const busy = ref(false);
function open(d?: Domain) {
  error.value = "";
  Object.assign(form, { name: d?.name ?? "", source: d && !d.bundle_endpoint ? "bundle" : "endpoint", endpoint: d?.bundle_endpoint ?? "https://", bundle: "" });
  editing.value = d?.name ?? "";
}
function parseBundle(): JWKS {
  let b: unknown;
  try {
    b = JSON.parse(form.bundle);
  } catch {
    throw new Error("The bundle isn't JSON.");
  }
  if (!b || typeof b !== "object" || !Array.isArray((b as JWKS).keys) || !(b as JWKS).keys.length) throw new Error("The bundle needs a keys array with at least one key.");
  return b as JWKS;
}
async function save() {
  error.value = "";
  busy.value = true;
  try {
    const src = form.source === "endpoint" ? { bundle_endpoint: form.endpoint.trim() } : { bundle: parseBundle() };
    if (editing.value === "") await call(api.POST("/enterprises/{enterprise}/trust-domains", { params: { path: path.value }, body: { name: form.name.trim(), ...src } }));
    else
      await call(
        api.PATCH("/enterprises/{enterprise}/trust-domains/{trust_domain}", {
          params: { path: { ...path.value, trust_domain: editing.value! } },
          body: form.source === "endpoint" ? src : { bundle_endpoint: "", ...src },
        }),
      );
    editing.value = null;
    round.value++;
  } catch (e) {
    error.value = e instanceof Error && !("status" in e) ? e.message : failure(e);
  } finally {
    busy.value = false;
  }
}
const listError = ref("");
async function remove(d: Domain) {
  if (!confirm(`Stop trusting ${d.name}? Tokens Hagane accepted from it stop working at once.`)) return;
  listError.value = "";
  try {
    await done(api.DELETE("/enterprises/{enterprise}/trust-domains/{trust_domain}", { params: { path: { ...path.value, trust_domain: d.name } } }));
    round.value++;
  } catch (e) {
    listError.value = failure(e);
  }
}
</script>

<template>
  <div class="stack">
    <div class="head">
      <div>
        <h2 class="h">Workload identity</h2>
        <p class="secondary small intro">
          SPIFFE trust domains whose workloads may sign in. A bot bound to a SPIFFE ID in a domain authenticates with a JWT-SVID for that ID, signed by one of the
          domain's keys and addressed to Hagane.
        </p>
      </div>
      <button v-if="write && editing === null" type="button" class="btn btn-primary" @click="open()"><Icon name="plus" />Trust a domain</button>
    </div>
    <p v-if="listError" class="text-danger" role="alert">{{ listError }}</p>

    <form v-if="editing !== null" class="box" :aria-label="editing ? `New keys for ${editing}` : 'Trust a domain'" @submit.prevent="save">
      <h3 class="box-header hh">{{ editing ? `New keys for ${editing}` : "Trust a domain" }}</h3>
      <fieldset class="pad stack-sm plain" :disabled="busy">
        <div v-if="!editing" class="field">
          <label for="td-name">Trust domain</label>
          <input id="td-name" v-model="form.name" class="input mono narrow-input" required pattern="[a-z0-9._\-]+" maxlength="255" placeholder="prod.example.com" autocomplete="off" spellcheck="false" />
          <p class="help small secondary">As in spiffe://<span class="mono">{{ form.name || "prod.example.com" }}</span>/…</p>
        </div>
        <div class="field">
          <span class="label">Keys from</span>
          <label class="choice"><input v-model="form.source" type="radio" value="endpoint" /> Its bundle endpoint, refreshed from now on</label>
          <label class="choice"><input v-model="form.source" type="radio" value="bundle" /> A bundle I paste</label>
        </div>
        <div v-if="form.source === 'endpoint'" class="field">
          <label for="td-ep">Bundle endpoint</label>
          <input id="td-ep" v-model="form.endpoint" type="url" class="input mono" required pattern="https://.*" maxlength="2048" />
          <p class="help small secondary">Fetched now, so it must answer; it must be a public address unless the operator allows private ones.</p>
        </div>
        <div v-else class="field">
          <label for="td-bundle">Bundle</label>
          <textarea id="td-bundle" v-model="form.bundle" class="input mono" rows="6" required spellcheck="false" placeholder='{"keys": [{"kty": "EC", "kid": "…", …}]}' />
          <p class="help small secondary">A JWK set or SPIFFE bundle: public keys only.</p>
        </div>
        <p v-if="editing" class="small text-attention"><Icon name="alert" :size="12" /> New keys revoke the tokens Hagane accepted under the old ones.</p>
        <div class="field-row">
          <button type="submit" class="btn btn-primary">{{ editing ? "Save keys" : "Trust domain" }}</button>
          <button type="button" class="btn" @click="editing = null">Cancel</button>
        </div>
        <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
      </fieldset>
    </form>

    <section class="box" aria-labelledby="td-list-h">
      <h3 id="td-list-h" class="box-header hh">Trust domains</h3>
      <ErrorState v-if="domains.error" :error="domains.error" />
      <Loading v-else-if="!domains.data" />
      <p v-else-if="!domains.data.items.length" class="box-empty">None. Bots sign in with tokens only.</p>
      <ul v-else class="list">
        <li v-for="d in domains.data.items" :key="d.name" class="row domain">
          <Icon name="shield-lock" class="secondary" />
          <div class="grow">
            <p class="mono strong">{{ d.name }}</p>
            <p class="small secondary">
              <template v-if="d.bundle_endpoint">From <span class="mono">{{ d.bundle_endpoint }}</span><template v-if="d.refreshed_at">, refreshed <RelTime :at="d.refreshed_at" /></template></template>
              <template v-else>A pasted bundle</template>; trusted since <RelTime :at="d.created_at" />.
            </p>
            <p class="small">
              {{ d.keys.length }} {{ d.keys.length === 1 ? "key" : "keys" }}:
              <span v-for="(k, i) in d.keys" :key="k.kid" class="mono"
                >{{ i ? ", " : "" }}{{ k.kid }} ({{ k.alg ? `${k.kty} ${k.alg}` : k.kty }})</span
              >
            </p>
            <p v-if="d.refresh_error" class="small text-danger">The last refresh failed: {{ d.refresh_error }}. The keys are as they were.</p>
          </div>
          <template v-if="write">
            <button type="button" class="btn btn-small" :aria-label="`New keys for ${d.name}`" @click="open(d)"><Icon name="key" />New keys</button>
            <button type="button" class="btn btn-small btn-danger" :aria-label="`Stop trusting ${d.name}`" @click="remove(d)"><Icon name="trash" /></button>
          </template>
        </li>
      </ul>
    </section>

    <AgentIssuers />
  </div>
</template>

<style scoped>
.head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: var(--space-3);
}

.h {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro {
  margin: var(--space-1) 0 0;
}

.hh {
  margin: 0;
  font-size: var(--font-size-base);
}

.pad {
  padding: var(--space-4);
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
