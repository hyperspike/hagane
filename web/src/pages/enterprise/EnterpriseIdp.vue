<script setup lang="ts">
// Enterprise settings › Sign-in › one identity provider (or a new one).
// Its kind, issuer and subject claim are fixed once made: the identities
// linked to it are subjects at that issuer. The client secret goes in and
// never comes back out.
import { computed, reactive, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { useEnterprise } from "@/lib/enterprise";
import { param } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";

type Idp = components["schemas"]["EnterpriseIdentityProvider"];
const route = useRoute();
const router = useRouter();
const { slug, can } = useEnterprise();
const write = computed(() => can("enterprise.idps.write"));
const isNew = computed(() => route.name === "enterprise-idp-new");
const id = computed(() => param(route.params.idp));
const idp = useLoad(
  () => (isNew.value ? "" : `${slug.value}/${id.value}`),
  () => (isNew.value ? Promise.resolve(null) : call(api.GET("/enterprises/{enterprise}/identity-providers/{idp}", { params: { path: { enterprise: slug.value, idp: id.value } } }))),
);
const blank = () => ({
  slug: "",
  kind: "oidc" as Idp["kind"],
  issuer: "https://",
  tenant_id: "",
  client_id: "",
  client_secret: "",
  clearSecret: false,
  subject_claim: "sub",
  scopes: "openid profile email",
  display_name: "",
  auto_provision: false,
  session_hours: 12,
  idle_hours: 2,
  required_acr: "",
  disabled: false,
});
const form = reactive(blank());
watch(
  () => idp.data,
  (p) => {
    if (!p) return;
    Object.assign(form, {
      slug: p.slug,
      kind: p.kind,
      issuer: p.issuer,
      tenant_id: p.tenant_id ?? "",
      client_id: p.client_id,
      client_secret: "",
      clearSecret: false,
      subject_claim: p.subject_claim,
      scopes: p.scopes.join(" "),
      display_name: p.display_name,
      auto_provision: p.auto_provision,
      session_hours: p.session_ttl / 3600,
      idle_hours: p.idle_timeout / 3600,
      required_acr: p.required_acr.join(" "),
      disabled: p.disabled,
    });
  },
  { immediate: true },
);
const words = (s: string) => s.split(/\s+/).filter(Boolean);
const busy = ref(false);
const error = ref("");
const saved = ref(false);
const listLink = computed(() => ({ name: "enterprise-idps", params: { enterprise: slug.value } }));
async function save() {
  busy.value = true;
  error.value = "";
  saved.value = false;
  try {
    const common = {
      client_id: form.client_id.trim(),
      scopes: words(form.scopes),
      display_name: form.display_name.trim(),
      auto_provision: form.auto_provision,
      session_ttl: Math.round(form.session_hours * 3600),
      idle_timeout: Math.round(form.idle_hours * 3600),
      required_acr: words(form.required_acr),
    };
    if (isNew.value) {
      const p = await call(
        api.POST("/enterprises/{enterprise}/identity-providers", {
          params: { path: { enterprise: slug.value } },
          body: {
            slug: form.slug.trim(),
            kind: form.kind,
            ...common,
            ...(form.kind === "entra" ? { tenant_id: form.tenant_id.trim() } : { issuer: form.issuer.trim(), subject_claim: form.subject_claim.trim() || "sub" }),
            ...(form.client_secret ? { client_secret: form.client_secret } : {}),
          },
        }),
      );
      await router.replace({ name: "enterprise-idp", params: { enterprise: slug.value, idp: p.slug } });
    } else {
      idp.data = await call(
        api.PATCH("/enterprises/{enterprise}/identity-providers/{idp}", {
          params: { path: { enterprise: slug.value, idp: id.value } },
          body: { ...common, disabled: form.disabled, ...(form.client_secret ? { client_secret: form.client_secret } : form.clearSecret ? { client_secret: "" } : {}) },
        }),
      );
    }
    saved.value = true;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const origin = window.location.origin;
</script>

<template>
  <div class="stack">
    <p class="back"><RouterLink :to="listLink" class="small"><Icon name="arrow-left" :size="12" /> Sign-in</RouterLink></p>
    <ErrorState v-if="idp.error" :error="idp.error" />
    <Loading v-else-if="!isNew && !idp.data" />
    <form v-else class="box" aria-labelledby="eid-h" @submit.prevent="save">
      <h2 id="eid-h" class="box-header hh">{{ isNew ? "New identity provider" : form.display_name || form.slug }}</h2>
      <fieldset class="pad stack-sm plain" :disabled="!write || busy">
        <div class="two">
          <div class="field">
            <label for="eid-slug">Slug</label>
            <input id="eid-slug" v-model="form.slug" class="input mono" required pattern="[a-z0-9][a-z0-9\-]*" maxlength="63" :disabled="!isNew" autocomplete="off" spellcheck="false" placeholder="okta" />
            <p class="help small secondary">In its sign-in path: <span class="mono">/login/{{ form.slug || "…" }}</span></p>
          </div>
          <div class="field">
            <label for="eid-kind">Kind</label>
            <select id="eid-kind" v-model="form.kind" class="input" :disabled="!isNew">
              <option value="oidc">OpenID Connect</option>
              <option value="entra">Microsoft Entra ID (one tenant)</option>
            </select>
          </div>
        </div>
        <div v-if="form.kind === 'entra'" class="field">
          <label for="eid-tenant">Tenant ID</label>
          <input id="eid-tenant" v-model="form.tenant_id" class="input mono" required :disabled="!isNew" autocomplete="off" spellcheck="false" placeholder="00000000-0000-0000-0000-000000000000" />
          <p class="help small secondary">A tenant's GUID, not common or organizations. The issuer follows from it, and the subject is oid.</p>
        </div>
        <div v-else class="two">
          <div class="field">
            <label for="eid-issuer">Issuer</label>
            <input id="eid-issuer" v-model="form.issuer" type="url" class="input mono" required maxlength="500" :disabled="!isNew" autocomplete="off" spellcheck="false" />
          </div>
          <div class="field">
            <label for="eid-sub">Subject claim</label>
            <input id="eid-sub" v-model="form.subject_claim" class="input mono" maxlength="100" :disabled="!isNew" autocomplete="off" spellcheck="false" />
          </div>
        </div>
        <p v-if="!isNew" class="help small secondary">Its kind, issuer and subject claim can't change: the identities linked to it are subjects at that issuer.</p>
        <div class="two">
          <div class="field">
            <label for="eid-client">Client ID</label>
            <input id="eid-client" v-model="form.client_id" class="input mono" required maxlength="500" autocomplete="off" spellcheck="false" />
          </div>
          <div class="field">
            <label for="eid-secret">Client secret <span class="muted">{{ isNew ? "(for a confidential client)" : idp.data?.has_client_secret ? "(set; type to replace)" : "(none)" }}</span></label>
            <input id="eid-secret" v-model="form.client_secret" type="password" class="input mono" maxlength="1000" autocomplete="new-password" :disabled="form.clearSecret" />
            <label v-if="!isNew && idp.data?.has_client_secret" class="choice small"><input v-model="form.clearSecret" type="checkbox" /> Remove the secret</label>
          </div>
        </div>
        <p v-if="!isNew && idp.data" class="small">
          Register <span class="mono">{{ origin }}{{ idp.data.callback_path }}</span> as the redirect URI at the provider.
        </p>
        <div class="two">
          <div class="field">
            <label for="eid-name">Button label</label>
            <input id="eid-name" v-model="form.display_name" class="input" maxlength="100" placeholder="Sign in with Okta" />
          </div>
          <div class="field">
            <label for="eid-scopes">Scopes</label>
            <input id="eid-scopes" v-model="form.scopes" class="input mono" autocomplete="off" spellcheck="false" />
            <p class="help small secondary">Separated by spaces; must include openid.</p>
          </div>
        </div>
        <div class="three">
          <div class="field">
            <label for="eid-ttl">Sessions last (hours)</label>
            <input id="eid-ttl" v-model.number="form.session_hours" type="number" min="0.25" max="720" step="0.25" class="input" />
          </div>
          <div class="field">
            <label for="eid-idle">Idle timeout (hours)</label>
            <input id="eid-idle" v-model.number="form.idle_hours" type="number" min="0.25" max="720" step="0.25" class="input" />
          </div>
          <div class="field">
            <label for="eid-acr">Required ACR <span class="muted">(optional)</span></label>
            <input id="eid-acr" v-model="form.required_acr" class="input mono" autocomplete="off" spellcheck="false" placeholder="phr" />
          </div>
        </div>
        <label class="choice"><input v-model="form.auto_provision" type="checkbox" /> Someone new who signs in gets an account</label>
        <label v-if="!isNew" class="choice"><input v-model="form.disabled" type="checkbox" /> Disabled: nobody signs in with it, and its sessions stop working</label>
        <div v-if="write" class="form-actions">
          <button type="submit" class="btn btn-primary">{{ isNew ? "Create provider" : "Save" }}</button>
          <span v-if="saved" class="small text-success" role="status">Saved.</span>
        </div>
        <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
      </fieldset>
    </form>
  </div>
</template>

<style scoped>
.back {
  margin: 0;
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

.stack-sm > p {
  margin: 0;
}

.two {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: var(--space-3);
}

.three {
  display: grid;
  grid-template-columns: 1fr 1fr 1fr;
  gap: var(--space-3);
}

.choice {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  font-weight: normal;
}
</style>
