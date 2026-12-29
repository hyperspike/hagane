<script setup lang="ts">
// /device: letting hags sign in as you (RFC 8628). `hags auth login`
// shows a code and opens this page with it; you check it's the same code,
// see the device and where it asked from, and approve or refuse.
import { computed, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import RelTime from "@/components/RelTime.vue";
import { ApiError, call } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { session } from "@/lib/session";
import { describeUserAgent } from "@/lib/useragent";

type Device = components["schemas"]["DeviceAuthorization"];

const route = useRoute();
const router = useRouter();
const typed = ref(typeof route.query.code === "string" ? route.query.code : "");
/** The code as the server takes it: 8 letters. */
const code = computed(() => typed.value.toUpperCase().replace(/[^A-Z]/g, ""));
const device = ref<Device>();
const lookupError = ref<ApiError>();
const busy = ref(false);
const error = ref("");
const decided = ref<"approved" | "denied">();
const loginLink = computed(() => ({ name: "login", query: { return_to: route.fullPath } }));

async function look() {
  if (code.value.length !== 8) return;
  busy.value = true;
  error.value = "";
  lookupError.value = undefined;
  device.value = undefined;
  try {
    device.value = await call(api.GET("/user/device-authorizations/{user_code}", { params: { path: { user_code: code.value } } }));
    if (route.query.code !== code.value) void router.replace({ query: { code: code.value } });
  } catch (e) {
    lookupError.value = e instanceof ApiError ? e : new ApiError(0, undefined);
  } finally {
    busy.value = false;
  }
}

async function decide(approve: boolean) {
  busy.value = true;
  error.value = "";
  const path = { params: { path: { user_code: code.value } } };
  try {
    if (approve) await done(api.POST("/user/device-authorizations/{user_code}/approve", path));
    else await done(api.POST("/user/device-authorizations/{user_code}/deny", path));
    decided.value = approve ? "approved" : "denied";
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}

// A code in the address (hags opened the page) is looked up once someone is signed in.
watch(
  () => session.user,
  (u) => {
    if (u && code.value.length === 8 && !device.value && !decided.value) void look();
  },
  { immediate: true },
);
const shown = (c: string) => (c.length === 8 ? `${c.slice(0, 4)}-${c.slice(4)}` : c);
</script>

<template>
  <div class="container page narrow stack">
    <h1 class="title">Sign in a device</h1>
    <p v-if="session.user === null" class="secondary">
      <RouterLink :to="loginLink">Sign in</RouterLink> first, then come back to this page to approve the code your device shows.
    </p>
    <template v-else-if="session.user">
      <section v-if="decided" class="box pad" role="status">
        <p v-if="decided === 'approved'"><Icon name="check" /> Approved. Go back to your terminal: hags is signed in as {{ session.user.login }}.</p>
        <p v-else>Refused. The device isn't signed in, and its code no longer works.</p>
        <p class="small secondary">You can sign devices out in <RouterLink :to="{ name: 'user-sessions' }">Sessions</RouterLink>.</p>
      </section>
      <form v-else-if="!device" class="box pad stack" @submit.prevent="look">
        <label for="dev-code"><strong>The code your device shows</strong></label>
        <p class="small secondary">From <span class="mono">hags auth login</span>. Codes last 15 minutes.</p>
        <div class="field-row">
          <input id="dev-code" v-model="typed" class="input mono code" autocomplete="off" spellcheck="false" placeholder="XXXX-XXXX" maxlength="9" />
          <button type="submit" class="btn btn-primary" :disabled="busy || code.length !== 8">Continue</button>
        </div>
        <ErrorState v-if="lookupError" :error="lookupError" />
      </form>
      <section v-else class="box pad stack" aria-labelledby="dev-h">
        <h2 id="dev-h" class="h">{{ device.client }} wants to sign in as {{ session.user.login }}</h2>
        <p class="code-shown mono" aria-label="The code">{{ shown(code) }}</p>
        <p class="small">Check that your terminal shows this same code. If you didn't run <span class="mono">hags auth login</span> just now, refuse it: someone may be trying to get you to sign them in.</p>
        <dl class="facts small">
          <dt>Device</dt>
          <dd>{{ device.device_name || "No name given" }}</dd>
          <dt>From</dt>
          <dd><span class="mono">{{ device.source_ip || "an address not kept" }}</span>, <RelTime :at="device.created_at" /></dd>
          <dt>Program</dt>
          <dd :title="device.user_agent || undefined">{{ describeUserAgent(device.user_agent) }}</dd>
          <dt>May do</dt>
          <dd v-if="device.scopes.length"><span v-for="s in device.scopes" :key="s" class="tag tag-outline scope">{{ s }}</span></dd>
          <dd v-else>Everything you may do</dd>
        </dl>
        <p class="small secondary">It renews its own token while it's used, for up to a year. Sign it out any time in Sessions.</p>
        <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
        <div class="field-row">
          <button type="button" class="btn btn-primary" :disabled="busy" @click="decide(true)">Approve</button>
          <button type="button" class="btn btn-danger" :disabled="busy" @click="decide(false)">Refuse</button>
        </div>
      </section>
    </template>
  </div>
</template>

<style scoped>
.narrow {
  max-width: 640px;
}

.title {
  margin: 0;
  font-size: var(--font-size-h2);
  font-weight: normal;
}

.stack > p,
.box p {
  margin: 0;
}

.pad {
  padding: var(--space-4);
}

.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.code {
  width: 12ch;
  text-transform: uppercase;
  letter-spacing: 0.1em;
}

.code-shown {
  font-size: var(--font-size-h2);
  letter-spacing: 0.15em;
}

.facts {
  display: grid;
  grid-template-columns: max-content 1fr;
  gap: var(--space-1) var(--space-3);
  margin: 0;
}

.facts dt {
  color: var(--color-text-muted);
}

.facts dd {
  margin: 0;
}

.scope {
  margin-right: var(--space-1);
}
</style>
