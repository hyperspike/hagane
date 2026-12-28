<script setup lang="ts">
import { computed } from "vue";
import { useRoute } from "vue-router";
import type { ApiError } from "@/lib/load";
import { session, signInURL } from "@/lib/session";
import { stepUpTarget, stepUpURL } from "@/lib/stepup";
import { t } from "@/lib/i18n";
import Icon from "./Icon.vue";

const props = defineProps<{ error: ApiError }>();
const route = useRoute();
// An org that requires its IdP: the server names where to sign in. Only a
// /login/{slug} path of this host is followed.
const ssoURL = computed(() => {
  const to = props.error.problem?.code === "sso_required" ? props.error.problem.sign_in : undefined;
  return to && /^\/login\/[A-Za-z0-9._-]+$/.test(to) ? signInURL(to, route.fullPath) : undefined;
});
// A page that needs a recent sign-in: sign in again, and come back.
const stepUpLink = computed(() => {
  const to = stepUpTarget(props.error.problem);
  return to ? stepUpURL(to, route.fullPath) : undefined;
});
const title = computed(() => {
  if (stepUpLink.value) return t("error.step-up");
  if (ssoURL.value) return t("error.sso");
  if (props.error.status === 404) return t("error.not-found");
  if (props.error.status === 401) return t("error.unauthorized");
  if (props.error.status === 403) return t("error.forbidden");
  return props.error.problem?.title ?? t("error.other");
});
// Private repos are 404 to people signed out, so offer to sign in.
const offerSignIn = computed(() => session.user === null && (props.error.status === 404 || props.error.status === 401));
const detail = computed(() => {
  if (stepUpLink.value) return t("error.step-up.detail");
  if (ssoURL.value) return t("error.sso.detail");
  if (props.error.status === 404) return t("error.not-found.detail");
  return props.error.problem?.detail;
});
</script>

<template>
  <div class="box error" role="alert">
    <Icon name="alert" :size="24" />
    <h2>{{ title }}</h2>
    <p v-if="detail" class="muted">{{ detail }}</p>
    <a v-if="stepUpLink" :href="stepUpLink" class="btn btn-primary">{{ t("step-up.go") }}</a>
    <a v-else-if="ssoURL" :href="ssoURL" class="btn btn-primary">{{ t("app.sign-in") }}</a>
    <RouterLink v-else-if="offerSignIn" :to="{ name: 'login', query: { return_to: route.fullPath } }" class="btn btn-primary">{{ t("app.sign-in") }}</RouterLink>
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
