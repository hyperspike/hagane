<script setup lang="ts">
// Enterprise settings › SSH certificates: user-certificate authorities
// whose certificates log the enterprise's people in to git over SSH, as
// themselves. A CA can be limited to some orgs. Removing one is final: its
// key can't be trusted again.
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

type CA = components["schemas"]["SSHCertificateAuthority"];
const { slug, can } = useEnterprise();
const write = computed(() => can("enterprise.security.write"));
const path = computed(() => ({ enterprise: slug.value }));
const round = ref(0);
const cas = useLoad(
  () => `${slug.value}#${round.value}`,
  () => call(api.GET("/enterprises/{enterprise}/ssh-certificate-authorities", { params: { path: path.value } })),
);
const live = computed(() => cas.data?.items.filter((c) => !c.removed_at) ?? []);
const removed = computed(() => cas.data?.items.filter((c) => c.removed_at) ?? []);

const adding = ref(false);
const form = reactive({ name: "", key: "", orgs: "" });
const error = ref("");
const busy = ref(false);
function open() {
  Object.assign(form, { name: "", key: "", orgs: "" });
  error.value = "";
  adding.value = true;
}
async function save() {
  error.value = "";
  busy.value = true;
  try {
    const orgs = form.orgs.split(/[\s,]+/).filter(Boolean);
    await call(
      api.POST("/enterprises/{enterprise}/ssh-certificate-authorities", {
        params: { path: path.value },
        body: { name: form.name.trim(), key: form.key.trim(), ...(orgs.length ? { orgs } : {}) },
      }),
    );
    adding.value = false;
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const listError = ref("");
async function remove(c: CA) {
  if (!confirm(`Stop trusting ${c.name}? Its certificates stop logging in at once, and its key can't be trusted again.`)) return;
  listError.value = "";
  try {
    await done(api.DELETE("/enterprises/{enterprise}/ssh-certificate-authorities/{ca_id}", { params: { path: { ...path.value, ca_id: c.id } } }));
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
        <h2 class="h">SSH certificates</h2>
        <p class="secondary small intro">
          Certificate authorities whose user certificates log in to git over SSH, as the person a certificate's principal names, with their own permissions. A
          principal is a Hagane login; bots and agents are refused, as are certificates with force-command.
        </p>
      </div>
      <button v-if="write && !adding" type="button" class="btn btn-primary" @click="open()"><Icon name="plus" />Trust a CA</button>
    </div>
    <p v-if="listError" class="text-danger" role="alert">{{ listError }}</p>

    <form v-if="adding" class="box" aria-label="Trust a CA" @submit.prevent="save">
      <h3 class="box-header hh">Trust a CA</h3>
      <fieldset class="pad stack-sm plain" :disabled="busy">
        <div class="field">
          <label for="ca-name">Name</label>
          <input id="ca-name" v-model="form.name" class="input narrow-input" required maxlength="100" placeholder="Vault SSH" autocomplete="off" />
        </div>
        <div class="field">
          <label for="ca-key">Public key</label>
          <textarea id="ca-key" v-model="form.key" class="input mono" rows="3" required maxlength="16384" spellcheck="false" placeholder="ssh-ed25519 AAAA… ca" />
          <p class="help small secondary">The CA's .pub file: one line, Ed25519, ECDSA, or RSA of 2048 bits or more.</p>
        </div>
        <div class="field">
          <label for="ca-orgs">Organizations <span class="muted">(optional)</span></label>
          <input id="ca-orgs" v-model="form.orgs" class="input mono narrow-input" maxlength="2000" autocomplete="off" spellcheck="false" placeholder="every org" />
          <p class="help small secondary">Limit its certificates to these orgs' repositories, separated by spaces or commas.</p>
        </div>
        <div class="field-row">
          <button type="submit" class="btn btn-primary">Trust CA</button>
          <button type="button" class="btn" @click="adding = false">Cancel</button>
        </div>
        <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
      </fieldset>
    </form>

    <section class="box" aria-labelledby="ca-list-h">
      <h3 id="ca-list-h" class="box-header hh">Trusted</h3>
      <ErrorState v-if="cas.error" :error="cas.error" />
      <Loading v-else-if="!cas.data" />
      <p v-else-if="!live.length" class="box-empty">None. People log in to git over SSH with their own keys.</p>
      <ul v-else class="list">
        <li v-for="c in live" :key="c.id" class="row">
          <Icon name="shield-lock" class="secondary" />
          <div class="grow">
            <p class="strong">{{ c.name }}</p>
            <p class="mono small secondary">{{ c.fingerprint }}</p>
            <p class="small secondary">
              {{ c.orgs.length ? `Only ${c.orgs.join(", ")}` : "Every org" }}; trusted <RelTime :at="c.created_at" /><template v-if="c.created_by"> by {{ c.created_by }}</template
              >.<template v-if="!c.registered"> <span class="text-danger">gitdb doesn't have it yet.</span></template>
            </p>
          </div>
          <button v-if="write" type="button" class="btn btn-small btn-danger" :aria-label="`Stop trusting ${c.name}`" @click="remove(c)"><Icon name="trash" /></button>
        </li>
      </ul>
    </section>

    <section v-if="removed.length" class="box" aria-labelledby="ca-removed-h">
      <h3 id="ca-removed-h" class="box-header hh">Removed</h3>
      <ul class="list">
        <li v-for="c in removed" :key="c.id" class="row">
          <div class="grow">
            <p>{{ c.name }} <span class="mono small secondary">{{ c.fingerprint }}</span></p>
            <p class="small secondary">Removed <RelTime :at="c.removed_at!" />; its key can't be trusted again.</p>
          </div>
        </li>
      </ul>
    </section>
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
