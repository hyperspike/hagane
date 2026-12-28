<script setup lang="ts">
// Enterprise settings › Sign-in › one identity provider (or a new one).
// Its kind, issuer and subject claim are fixed once made: the identities
// linked to it are subjects at that issuer. The client secret goes in and
// never comes back out. A SAML provider is set up from its IdP's
// metadata instead: its issuer is the metadata's entity ID, and new
// metadata (a new signing certificate) can replace it. Hagane's own
// certificate for it (signing requests, and for encrypted assertions) is
// shown, and can be rotated.
import { computed, reactive, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import IdpSharedSignals from "@/components/security/IdpSharedSignals.vue";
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
  saml_metadata: "",
  allow_idp_initiated: false,
  require_encrypted: false,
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
      saml_metadata: "",
      allow_idp_initiated: p.saml?.allow_idp_initiated ?? false,
      require_encrypted: p.saml?.require_encrypted_assertions ?? false,
    });
  },
  { immediate: true },
);
const saml = computed(() => form.kind === "saml");
// Each kind's own default subject.
watch(
  () => form.kind,
  (k) => {
    if (!isNew.value) return;
    if (k === "saml" && form.subject_claim === "sub") form.subject_claim = "nameid";
    if (k !== "saml" && form.subject_claim === "nameid") form.subject_claim = "sub";
  },
);
async function readMetadata(e: Event) {
  const f = (e.target as HTMLInputElement).files?.[0];
  if (f) form.saml_metadata = await f.text();
}
const day = (s: string) => new Date(s).toLocaleDateString(undefined, { year: "numeric", month: "short", day: "numeric" });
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
      ...(saml.value ? {} : { client_id: form.client_id.trim(), scopes: words(form.scopes) }),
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
            ...(form.kind === "entra"
              ? { tenant_id: form.tenant_id.trim() }
              : saml.value
                ? {
                    saml_metadata: form.saml_metadata,
                    subject_claim: form.subject_claim.trim() || "nameid",
                    saml_allow_idp_initiated: form.allow_idp_initiated,
                    saml_require_encrypted_assertions: form.require_encrypted,
                  }
                : { issuer: form.issuer.trim(), subject_claim: form.subject_claim.trim() || "sub" }),
            ...(form.client_secret ? { client_secret: form.client_secret } : {}),
          },
        }),
      );
      await router.replace({ name: "enterprise-idp", params: { enterprise: slug.value, idp: p.slug } });
    } else {
      idp.data = await call(
        api.PATCH("/enterprises/{enterprise}/identity-providers/{idp}", {
          params: { path: { enterprise: slug.value, idp: id.value } },
          body: {
            ...common,
            disabled: form.disabled,
            ...(saml.value
              ? {
                  ...(form.saml_metadata ? { saml_metadata: form.saml_metadata } : {}),
                  saml_allow_idp_initiated: form.allow_idp_initiated,
                  saml_require_encrypted_assertions: form.require_encrypted,
                }
              : form.client_secret
                ? { client_secret: form.client_secret }
                : form.clearSecret
                  ? { client_secret: "" }
                  : {}),
          },
        }),
      );
    }
    saved.value = true;
    form.saml_metadata = "";
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const origin = window.location.origin;
const rotating = ref(false);
const rotateError = ref("");
async function rotate() {
  rotating.value = true;
  rotateError.value = "";
  try {
    idp.data = await call(
      api.POST("/enterprises/{enterprise}/identity-providers/{idp}/saml/rotate-key", { params: { path: { enterprise: slug.value, idp: id.value } } }),
    );
  } catch (e) {
    rotateError.value = failure(e);
  } finally {
    rotating.value = false;
  }
}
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
              <option value="saml">SAML 2.0</option>
            </select>
          </div>
        </div>
        <div v-if="form.kind === 'entra'" class="field">
          <label for="eid-tenant">Tenant ID</label>
          <input id="eid-tenant" v-model="form.tenant_id" class="input mono" required :disabled="!isNew" autocomplete="off" spellcheck="false" placeholder="00000000-0000-0000-0000-000000000000" />
          <p class="help small secondary">A tenant's GUID, not common or organizations. The issuer follows from it, and the subject is oid.</p>
        </div>
        <template v-else-if="saml">
          <div v-if="!isNew" class="field">
            <span class="label">Entity ID</span>
            <p class="mono small">{{ form.issuer }}</p>
          </div>
          <div class="field">
            <label for="eid-md">IdP metadata <span class="muted">{{ isNew ? "(XML)" : "(paste or load new metadata to replace it, such as for a new signing certificate)" }}</span></label>
            <textarea id="eid-md" v-model="form.saml_metadata" class="input mono md" :required="isNew" maxlength="200000" spellcheck="false" placeholder="<EntityDescriptor …>"></textarea>
            <input type="file" accept=".xml,application/samlmetadata+xml,text/xml" class="small" aria-label="Load the metadata from a file" @change="readMetadata" />
            <p class="help small secondary">It must send sign-ins by HTTP-Redirect to an https URL and name the certificate it signs with. Hagane signs its requests, when the server has a secret store for the key.</p>
          </div>
          <div class="field">
            <label for="eid-sub">Subject</label>
            <input id="eid-sub" v-model="form.subject_claim" class="input mono narrow" maxlength="100" :disabled="!isNew" autocomplete="off" spellcheck="false" />
            <p class="help small secondary">nameid for the assertion's NameID (persistent, not transient), or the name of the attribute that is the person's ID, as SCIM provisions it.</p>
          </div>
          <label class="choice"><input v-model="form.require_encrypted" type="checkbox" /> Refuse assertions that aren't encrypted to Hagane</label>
          <label class="choice"
            ><input v-model="form.allow_idp_initiated" type="checkbox" /> Take sign-in started at the IdP, such as from its app portal
            <span class="help small secondary">Such a sign-in isn't tied to the browser, so another site can sign someone in as someone else. Leave it off unless people need it.</span></label
          >
        </template>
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
        <div v-if="!saml" class="two">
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
        <p v-if="!isNew && idp.data && !saml" class="small">
          Register <span class="mono">{{ origin }}{{ idp.data.callback_path }}</span> as the redirect URI at the provider.
        </p>
        <div v-if="!isNew && idp.data?.saml" class="sp small">
          <p>At the IdP, add Hagane as a service provider from its metadata, <a :href="idp.data.saml.sp_metadata_url" class="mono">{{ idp.data.saml.sp_metadata_url }}</a>, or by hand:</p>
          <dl>
            <dt>Entity ID (audience)</dt>
            <dd class="mono">{{ idp.data.saml.sp_entity_id }}</dd>
            <dt>Assertion consumer service (HTTP-POST)</dt>
            <dd class="mono">{{ idp.data.saml.acs_url }}</dd>
            <dt>Single logout (HTTP-Redirect or HTTP-POST)</dt>
            <dd class="mono">{{ idp.data.saml.sp_slo_url }}</dd>
            <dt>Its sign-in URL</dt>
            <dd class="mono">{{ idp.data.saml.sso_url || "(the metadata doesn't read)" }}</dd>
            <dt>Its single logout URL</dt>
            <dd>{{ idp.data.saml.slo_url || "None: signing out of Hagane doesn't sign out there." }}</dd>
            <dt>Its signing certificates</dt>
            <dd v-for="c in idp.data.saml.certificates" :key="c.sha256">
              {{ c.subject }}, until {{ day(c.not_after) }}<br /><span class="mono secondary fp">SHA-256 {{ c.sha256 }}</span>
            </dd>
            <dt>Hagane's certificate (signing, and encryption)</dt>
            <dd v-if="!idp.data.saml.sp_certificates.length">None yet: it's made at the first sign-in, when the server has a secret store.</dd>
            <dd v-for="(c, i) in idp.data.saml.sp_certificates" :key="c.sha256">
              {{ i === 0 ? "Current" : "Previous" }}, until {{ day(c.not_after) }}<template v-if="c.retires_at">; it still decrypts until {{ day(c.retires_at) }}</template
              ><br /><span class="mono secondary fp">SHA-256 {{ c.sha256 }}</span>
              <details>
                <summary>PEM</summary>
                <pre class="mono pem">{{ c.pem }}</pre>
              </details>
            </dd>
          </dl>
          <p v-if="write">
            <button type="button" class="btn btn-sm" :disabled="rotating" @click="rotate">Rotate Hagane's key</button>
            <span class="secondary"> Give the IdP the new certificate within 7 days: the old one stops decrypting then.</span>
          </p>
          <p v-if="rotateError" class="text-danger" role="alert">{{ rotateError }}</p>
        </div>
        <div class="two">
          <div class="field">
            <label for="eid-name">Button label</label>
            <input id="eid-name" v-model="form.display_name" class="input" maxlength="100" placeholder="Sign in with Okta" />
          </div>
          <div v-if="!saml" class="field">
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
            <label for="eid-acr">{{ saml ? "Required authentication context" : "Required ACR" }} <span class="muted">(optional)</span></label>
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
    <IdpSharedSignals v-if="!isNew && idp.data" :enterprise="slug" :idp="id" :write="write" />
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

.md {
  min-height: 8rem;
  font-size: var(--font-size-sm);
}

.narrow {
  max-width: 260px;
}

.label {
  font-weight: 600;
}

.field > p {
  margin: 0;
}

.sp p {
  margin: 0 0 var(--space-2);
}

.sp dl {
  display: grid;
  grid-template-columns: max-content 1fr;
  gap: var(--space-1) var(--space-3);
  margin: 0;
}

.sp dt {
  grid-column: 1;
  color: var(--color-text-secondary);
}

.sp dd {
  grid-column: 2;
  margin: 0;
  overflow-wrap: anywhere;
}

.fp {
  font-size: var(--font-size-sm);
}

.pem {
  margin: var(--space-1) 0 0;
  font-size: var(--font-size-sm);
  white-space: pre;
  overflow-x: auto;
}

.choice {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  font-weight: normal;
}
</style>
