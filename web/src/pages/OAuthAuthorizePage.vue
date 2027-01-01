<script setup lang="ts">
// /oauth/authorize/{id}: letting an OAuth app sign you in (docs/guides/
// oauth-apps.md). /login/oauth/authorize sends your browser here when an
// app the enterprise doesn't trust asks for scopes you haven't let it
// have; you see the app, whose it is, where it sends you back and what it
// may learn or do, and let it in or turn it away. Either way you go back
// to the app.
import { computed, ref, watch } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import { ApiError, call } from "@/lib/load";
import { callSettled, failure } from "@/lib/mutate";
import { session } from "@/lib/session";

type Authorization = components["schemas"]["OAuthAuthorization"];

const route = useRoute();
const id = computed(() => String(route.params.id ?? ""));
const request = ref<Authorization>();
const lookupError = ref<ApiError>();
const busy = ref(false);
const error = ref("");
const leaving = ref(false);
const loginLink = computed(() => ({ name: "login", query: { return_to: route.fullPath } }));

/** What each scope lets the app have, in words. */
const meaning: Record<string, string> = {
  openid: "Know who you are: your account's id",
  profile: "Your login and name",
  email: "Your email address",
  groups: "The organizations and teams you're in",
};
const describe = (s: string) => meaning[s] ?? `Act as you in Hagane: ${s}`;
const returnHost = computed(() => {
  try {
    return request.value ? new URL(request.value.redirect_uri).host : "";
  } catch {
    return "";
  }
});

async function look() {
  busy.value = true;
  lookupError.value = undefined;
  try {
    request.value = await call(api.GET("/user/oauth-authorizations/{authorization_id}", { params: { path: { authorization_id: id.value } } }));
  } catch (e) {
    lookupError.value = e instanceof ApiError ? e : new ApiError(0, undefined);
  } finally {
    busy.value = false;
  }
}

async function decide(approve: boolean) {
  busy.value = true;
  error.value = "";
  const path = { params: { path: { authorization_id: id.value } } };
  try {
    const out = approve
      ? await callSettled(api.POST("/user/oauth-authorizations/{authorization_id}/approve", path))
      : await callSettled(api.POST("/user/oauth-authorizations/{authorization_id}/deny", path));
    leaving.value = true;
    // Back to the app, at the address it registered.
    window.location.assign(out.redirect_to);
  } catch (e) {
    error.value = failure(e);
    busy.value = false;
  }
}

watch(
  () => session.user,
  (u) => {
    if (u && !request.value) void look();
  },
  { immediate: true },
);
</script>

<template>
  <div class="container page narrow stack">
    <h1 class="title">Sign in to an app</h1>
    <p v-if="session.user === null" class="secondary">
      <RouterLink :to="loginLink">Sign in</RouterLink> first, then come back to this page.
    </p>
    <template v-else-if="session.user">
      <ErrorState v-if="lookupError" :error="lookupError" />
      <section v-else-if="request" class="box pad stack" aria-labelledby="oauth-h">
        <h2 id="oauth-h" class="h">{{ request.name }} wants to sign you in as {{ session.user.login }}</h2>
        <dl class="facts small">
          <dt>Whose</dt>
          <dd>
            <template v-if="request.owner.kind === 'org'">The organization {{ request.owner.login }}</template>
            <template v-else>Your enterprise, {{ request.owner.login }}</template>
          </dd>
          <dt>Sends you back to</dt>
          <dd><span class="mono">{{ returnHost }}</span></dd>
          <dt>May have</dt>
          <dd>
            <ul class="scopes">
              <li v-for="s in request.scopes" :key="s">{{ describe(s) }}</li>
            </ul>
          </dd>
        </dl>
        <p class="small secondary">It stays let in until you turn it away in <RouterLink :to="{ name: 'user-sessions' }">Sessions</RouterLink>. If you didn't just sign in to {{ request.name }}, turn it away.</p>
        <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
        <div class="field-row">
          <button type="button" class="btn btn-primary" :disabled="busy || leaving" @click="decide(true)">Let it in</button>
          <button type="button" class="btn btn-danger" :disabled="busy || leaving" @click="decide(false)">Turn it away</button>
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

.scopes {
  margin: 0;
  padding-left: var(--space-4);
}
</style>
