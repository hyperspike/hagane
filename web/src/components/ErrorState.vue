<script setup lang="ts">
import { computed } from "vue";
import { useRoute } from "vue-router";
import type { ApiError } from "@/lib/load";
import { session, signInURL } from "@/lib/session";
import Icon from "./Icon.vue";

const props = defineProps<{ error: ApiError }>();
const route = useRoute();
// An org that requires its IdP: the server names where to sign in. Only a
// /login/{slug} path of this host is followed.
const ssoURL = computed(() => {
  const to = props.error.problem?.code === "sso_required" ? props.error.problem.sign_in : undefined;
  return to && /^\/login\/[A-Za-z0-9._-]+$/.test(to) ? signInURL(to, route.fullPath) : undefined;
});
const title = computed(() => {
  if (ssoURL.value) return "Sign in with your organization's identity provider";
  if (props.error.status === 404) return "Not found";
  if (props.error.status === 401) return "Sign in to see this";
  if (props.error.status === 403) return "You don't have access to this";
  return props.error.problem?.title ?? "Something went wrong";
});
// Private repos are 404 to people signed out, so offer to sign in.
const offerSignIn = computed(() => session.user === null && (props.error.status === 404 || props.error.status === 401));
const detail = computed(() => {
  if (ssoURL.value) return "This organization requires it for what you asked to see.";
  if (props.error.status === 404) return "It may have been moved or deleted, or you may not have access.";
  return props.error.problem?.detail;
});
</script>

<template>
  <div class="box error" role="alert">
    <Icon name="alert" :size="24" />
    <h2>{{ title }}</h2>
    <p v-if="detail" class="muted">{{ detail }}</p>
    <a v-if="ssoURL" :href="ssoURL" class="btn btn-primary">Sign in</a>
    <RouterLink v-else-if="offerSignIn" :to="{ name: 'login', query: { return_to: route.fullPath } }" class="btn btn-primary">Sign in</RouterLink>
  </div>
</template>

<style scoped>
.error {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: var(--space-2);
  padding: var(--space-8) var(--space-4);
  text-align: center;
  color: var(--color-text-secondary);
}

h2 {
  font-size: var(--font-size-h3);
  color: var(--color-text-default);
}
</style>
