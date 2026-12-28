<script setup lang="ts">
// Enterprise settings › Sign-in: the identity providers people sign in
// with, and which one an organization requires of its members.
import { computed, reactive, ref } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import SessionSettings from "@/components/security/SessionSettings.vue";
import { useEnterprise } from "@/lib/enterprise";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";

const { slug, can } = useEnterprise();
const write = computed(() => can("enterprise.idps.write"));
const path = computed(() => ({ enterprise: slug.value }));
const idps = useLoad(slug, () => call(api.GET("/enterprises/{enterprise}/identity-providers", { params: { path: path.value } })));
const link = (idp?: string) => (idp ? { name: "enterprise-idp", params: { enterprise: slug.value, idp } } : { name: "enterprise-idp-new", params: { enterprise: slug.value } });
const hours = (s: number) => (s % 3600 === 0 ? `${s / 3600}h` : `${Math.round(s / 60)}m`);

// Which provider an org requires.
const sso = reactive({ org: "", loaded: "", current: "", choice: "", busy: false, error: "", done: "" });
async function lookUp() {
  sso.error = "";
  sso.done = "";
  sso.busy = true;
  try {
    const r = await call(api.GET("/enterprises/{enterprise}/orgs/{org}/sso", { params: { path: { ...path.value, org: sso.org.trim() } } }));
    Object.assign(sso, { loaded: r.org, current: r.identity_provider, choice: r.identity_provider });
  } catch (e) {
    sso.loaded = "";
    sso.error = failure(e);
  } finally {
    sso.busy = false;
  }
}
async function setSso() {
  sso.error = "";
  sso.done = "";
  sso.busy = true;
  try {
    const r = await call(api.PUT("/enterprises/{enterprise}/orgs/{org}/sso", { params: { path: { ...path.value, org: sso.loaded } }, body: { identity_provider: sso.choice } }));
    sso.current = r.identity_provider;
    sso.done = r.identity_provider ? `${r.org} now requires ${r.identity_provider}.` : `${r.org} requires no provider.`;
  } catch (e) {
    sso.error = failure(e);
  } finally {
    sso.busy = false;
  }
}
const origin = window.location.origin;
const kinds: Record<string, string> = { oidc: "OIDC", entra: "Entra ID", saml: "SAML" };
</script>

<template>
  <div class="stack">
    <div class="head">
      <div>
        <h2 class="h">Sign-in</h2>
        <p class="secondary small intro">The OpenID Connect and SAML providers people sign in with. An organization can require one of them of its members.</p>
      </div>
      <RouterLink v-if="write" :to="link()" class="btn btn-primary"><Icon name="plus" />New provider</RouterLink>
    </div>

    <section class="box" aria-labelledby="ei-h">
      <h3 id="ei-h" class="box-header hh">Identity providers</h3>
      <ErrorState v-if="idps.error" :error="idps.error" />
      <Loading v-else-if="!idps.data" />
      <p v-else-if="!idps.data.items.length" class="box-empty">None yet.</p>
      <ul v-else class="list">
        <li v-for="p in idps.data.items" :key="p.slug" class="row idp">
          <Icon name="key" class="secondary" />
          <div class="grow">
            <p>
              <RouterLink :to="link(p.slug)" class="strong">{{ p.display_name || p.slug }}</RouterLink>
              {{ " " }}<span class="mono small secondary">{{ p.slug }}</span>{{ " " }}<span class="tag tag-outline">{{ kinds[p.kind] ?? p.kind }}</span
              >{{ " " }}<span v-if="p.disabled" class="tag tag-outline muted">Disabled</span>
            </p>
            <p class="small secondary mono ellipsis">{{ p.issuer }}</p>
            <p class="small secondary">
              Sign in at <span class="mono">{{ origin }}{{ p.sign_in_path }}</span>; sessions {{ hours(p.session_ttl) }}, idle {{ hours(p.idle_timeout) }}<template
                v-if="p.auto_provision"
                >; new people get an account</template
              >.
            </p>
          </div>
        </li>
      </ul>
    </section>

    <section class="box" aria-labelledby="ei-sso-h">
      <h3 id="ei-sso-h" class="box-header hh">Required by an organization</h3>
      <div class="pad stack-sm">
        <p class="small secondary">Members of an organization that requires a provider must have signed in with it to act there.</p>
        <form class="field-row" aria-label="Look up an organization" @submit.prevent="lookUp">
          <label for="ei-org" class="sr-only">Organization</label>
          <input id="ei-org" v-model="sso.org" class="input mono narrow-input" required placeholder="organization" autocomplete="off" spellcheck="false" />
          <button type="submit" class="btn" :disabled="sso.busy">Look up</button>
        </form>
        <form v-if="sso.loaded" class="field-row" :aria-label="`Provider ${sso.loaded} requires`" @submit.prevent="setSso">
          <label for="ei-req"><strong>{{ sso.loaded }}</strong> requires</label>
          <select id="ei-req" v-model="sso.choice" class="input narrow-input" :disabled="!write">
            <option value="">No provider</option>
            <option v-for="p in idps.data?.items ?? []" :key="p.slug" :value="p.slug" :disabled="p.disabled && p.slug !== sso.current">
              {{ p.display_name || p.slug }}{{ p.disabled ? " (disabled)" : "" }}
            </option>
          </select>
          <button v-if="write" type="submit" class="btn btn-primary" :disabled="sso.busy || sso.choice === sso.current">Save</button>
        </form>
        <p v-if="sso.done" class="small text-success" role="status">{{ sso.done }}</p>
        <p v-if="sso.error" class="text-danger" role="alert">{{ sso.error }}</p>
      </div>
    </section>
    <SessionSettings :enterprise="slug" :write="write" />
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
  padding: var(--space-3) var(--space-4);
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
  max-width: 260px;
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
</style>
