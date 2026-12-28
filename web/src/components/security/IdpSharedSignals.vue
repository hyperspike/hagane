<script setup lang="ts">
// An identity provider's Shared Signals receiver (docs/design/step-up-ssf-dbsc.md
// §2): the IdP pushes CAEP and RISC events to Hagane, which ends sessions,
// asks people to sign in again, or freezes them. The stream itself is set
// up at the IdP, with the push URL shown here.
import { reactive, ref, watch } from "vue";
import { api } from "@/api/client";
import { ApiError, call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";

const props = defineProps<{ enterprise: string; idp: string; write: boolean }>();
const path = () => ({ params: { path: { enterprise: props.enterprise, idp: props.idp } } });
const receiver = useLoad(
  () => `${props.enterprise}/${props.idp}`,
  () =>
    call(api.GET("/enterprises/{enterprise}/identity-providers/{idp}/ssf", path())).catch((e: unknown) => {
      if (e instanceof ApiError && e.status === 404) return null;
      throw e;
    }),
);
const form = reactive({ issuer: "https://", jwks_uri: "", audience: "", revoke_tokens: true });
watch(
  () => receiver.data,
  (r) => {
    if (r) Object.assign(form, { issuer: r.issuer, jwks_uri: r.jwks_uri, audience: r.audience === r.push_url ? "" : r.audience, revoke_tokens: r.revoke_tokens });
  },
  { immediate: true },
);
const error = ref("");
const busy = ref(false);
const when = (s?: string) => (s ? new Date(s).toLocaleString() : "never");
async function save() {
  busy.value = true;
  error.value = "";
  try {
    receiver.data = await call(
      api.PUT("/enterprises/{enterprise}/identity-providers/{idp}/ssf", {
        ...path(),
        body: { issuer: form.issuer.trim(), jwks_uri: form.jwks_uri.trim(), revoke_tokens: form.revoke_tokens, ...(form.audience.trim() ? { audience: form.audience.trim() } : {}) },
      }),
    );
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
async function remove() {
  busy.value = true;
  error.value = "";
  try {
    await done(api.DELETE("/enterprises/{enterprise}/identity-providers/{idp}/ssf", path()));
    receiver.data = null;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <section class="box pad stack" aria-labelledby="ssf-h">
    <h3 id="ssf-h" class="hh">Shared Signals</h3>
    <p class="small secondary">
      The identity provider can tell Hagane when it ends someone's session, their credentials change, their assurance drops, or their account is
      disabled (OpenID CAEP and RISC). Hagane then ends their sessions from this provider, asks them to sign in again, or freezes them.
    </p>
    <template v-if="receiver.data">
      <dl class="small">
        <dt>Push URL</dt>
        <dd class="mono">{{ receiver.data.push_url }}</dd>
        <dt>Delivery</dt>
        <dd class="mono">{{ receiver.data.delivery_method }}</dd>
        <dt>Last event</dt>
        <dd>{{ when(receiver.data.last_event_at) }}</dd>
        <dt>Last verified</dt>
        <dd>{{ when(receiver.data.last_verified_at) }}</dd>
      </dl>
      <p class="small secondary">Create a stream at the provider with push delivery to this URL.</p>
    </template>
    <form v-if="write" class="stack" @submit.prevent="save">
      <fieldset :disabled="busy" class="plain stack">
        <div class="field">
          <label for="ssf-iss">Transmitter issuer</label>
          <input id="ssf-iss" v-model="form.issuer" type="url" class="input mono" required maxlength="500" pattern="https://.*" spellcheck="false" />
        </div>
        <div class="field">
          <label for="ssf-jwks">JWKS URL <span class="muted">(optional: else from its /.well-known/ssf-configuration)</span></label>
          <input id="ssf-jwks" v-model="form.jwks_uri" type="url" class="input mono" maxlength="500" spellcheck="false" />
        </div>
        <div class="field">
          <label for="ssf-aud">Audience <span class="muted">(optional: the push URL)</span></label>
          <input id="ssf-aud" v-model="form.audience" class="input mono" maxlength="500" spellcheck="false" />
        </div>
        <label class="choice"
          ><input v-model="form.revoke_tokens" type="checkbox" /> When it disables or deletes an account, revoke that person's API tokens too
          <span class="help small secondary">Their sessions end and they're frozen either way. Turn this off only if SCIM deprovisions people and you'd rather it decided.</span></label
        >
        <div class="form-actions">
          <button type="submit" class="btn btn-primary">{{ receiver.data ? "Save" : "Receive signals" }}</button>
          <button v-if="receiver.data" type="button" class="btn btn-danger" @click="remove">Stop receiving</button>
        </div>
        <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
      </fieldset>
    </form>
  </section>
</template>

<style scoped>
.pad {
  padding: var(--space-4);
}

.hh {
  margin: 0;
  font-size: var(--font-size-base);
}

.plain {
  margin: 0;
  border: 0;
  min-width: 0;
}

dl {
  display: grid;
  grid-template-columns: max-content 1fr;
  gap: var(--space-1) var(--space-3);
  margin: 0;
}

dt {
  color: var(--color-text-secondary);
}

dd {
  margin: 0;
  overflow-wrap: anywhere;
}
</style>
