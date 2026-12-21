<script setup lang="ts">
// The sign-in page: one button per identity provider. Each goes to the
// server's /login/{slug}, which runs the OIDC flow and comes back to
// return_to with the session cookie set.
import { computed } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { call, useLoad } from "@/lib/load";
import { safeReturnTo } from "@/lib/returnto";
import { session, signInURL } from "@/lib/session";

const route = useRoute();
const returnTo = computed(() => safeReturnTo(route.query.return_to));
const providers = useLoad(() => true, () => call(api.GET("/identity-providers")));
</script>

<template>
  <div class="container page">
    <section class="box signin" aria-labelledby="signin-h">
      <header class="box-header"><h1 id="signin-h" class="h">Sign in to Hagane</h1></header>
      <div class="body stack">
        <p v-if="session.user" class="muted">
          You are signed in as <span class="strong">{{ session.user.login }}</span>.
          <RouterLink :to="returnTo">Continue</RouterLink>
        </p>
        <ErrorState v-if="providers.error" :error="providers.error" />
        <Loading v-else-if="providers.loading" />
        <p v-else-if="!providers.data?.items.length" class="muted">
          No sign-in provider is set up yet. An operator adds one with <code>hagane idp add</code>.
        </p>
        <ul v-else class="providers">
          <li v-for="p in providers.data.items" :key="p.slug">
            <a :href="signInURL(p.url, returnTo)" class="btn provider"><Icon name="shield-lock" />Sign in with {{ p.name }}</a>
          </li>
        </ul>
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
