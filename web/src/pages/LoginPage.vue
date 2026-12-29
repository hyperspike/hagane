<script setup lang="ts">
// The sign-in page: one button per identity provider. Each goes to the
// server's /login/{slug}, which runs the OIDC flow and comes back to
// return_to with the session cookie set. A local provider
// (docs/design/local-accounts.md) signs in here, with a passkey; its
// step-up comes back here (?provider=&step_up=1), and so does an
// invitation's link (#invitation=), to enrol.
import { computed, onMounted, ref } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LocalEnrol from "@/components/LocalEnrol.vue";
import Loading from "@/components/Loading.vue";
import { call, useLoad } from "@/lib/load";
import { invitationToken, passkeyFailure, providerSlug } from "@/lib/localaccounts";
import { passkeySignIn } from "@/lib/localSignIn";
import { passkeysSupported } from "@/lib/passkeys";
import { safeReturnTo } from "@/lib/returnto";
import { session, signInURL } from "@/lib/session";

const route = useRoute();
const returnTo = computed(() => safeReturnTo(route.query.return_to));
const providers = useLoad(() => true, () => call(api.GET("/identity-providers")));

const named = computed(() => providerSlug(route.query.provider));
const stepUp = computed(() => !!named.value && route.query.step_up === "1");
// The invitation's token, taken off the address at once: it shouldn't
// stay in the history.
const invitation = ref<{ provider: string; token: string }>();
onMounted(() => {
  const token = invitationToken(window.location.hash);
  if (token && named.value) {
    invitation.value = { provider: named.value, token };
    history.replaceState(history.state, "", `/login?provider=${encodeURIComponent(named.value)}`);
  }
});

const busy = ref(false);
const error = ref("");
async function passkey(slug: string) {
  busy.value = true;
  error.value = "";
  try {
    const to = await passkeySignIn(slug, returnTo.value, stepUp.value);
    // A full load drops every answer cached for whoever was here before.
    window.location.assign(to);
  } catch (e) {
    error.value = passkeyFailure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div class="container page">
    <section class="box signin" aria-labelledby="signin-h">
      <header class="box-header">
        <h1 id="signin-h" class="h">{{ invitation ? "Set up your Hagane account" : stepUp ? "Confirm it's you" : "Sign in to Hagane" }}</h1>
      </header>
      <div class="body stack">
        <LocalEnrol v-if="invitation" :provider="invitation.provider" :token="invitation.token" />
        <template v-else-if="stepUp && named">
          <p class="secondary">This is a sensitive action: confirm it with your passkey to continue.</p>
          <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
          <button type="button" class="btn btn-primary provider" :disabled="busy || !passkeysSupported()" @click="passkey(named)">
            <Icon name="passkey-fill" />Confirm with a passkey
          </button>
        </template>
        <template v-else>
          <p v-if="session.user" class="muted">
            You are signed in as <span class="strong">{{ session.user.login }}</span>.
            <RouterLink :to="returnTo">Continue</RouterLink>
          </p>
          <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
          <ErrorState v-if="providers.error" :error="providers.error" />
          <Loading v-else-if="providers.loading" />
          <p v-else-if="!providers.data?.items.length" class="muted">
            No sign-in provider is set up yet. An operator adds one with <code>hagane idp add</code>, or invites the first owner with
            <code>hagane local-account invite</code>.
          </p>
          <ul v-else class="providers">
            <li v-for="p in providers.data.items" :key="p.slug">
              <button v-if="p.local" type="button" class="btn provider" :disabled="busy || !passkeysSupported()" @click="passkey(p.slug)">
                <Icon name="passkey-fill" />Sign in with {{ p.name }}
              </button>
              <a v-else :href="signInURL(p.url, returnTo)" class="btn provider"><Icon name="shield-lock" />Sign in with {{ p.name }}</a>
            </li>
          </ul>
        </template>
      </div>
    </section>
  </div>
</template>

<style scoped>
.signin {
  max-width: 440px;
  margin: var(--space-8) auto 0;
}

.h {
  font-size: var(--font-size-lg);
  font-weight: var(--font-weight-semibold);
  text-align: center;
  width: 100%;
}

.body {
  padding: var(--space-4);
}

.body p {
  margin: 0;
}

.providers {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.provider {
  width: 100%;
  justify-content: center;
  height: 38px;
}
</style>
