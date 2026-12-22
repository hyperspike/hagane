<script setup lang="ts">
// Your enterprise's settings: a menu of the sections you may see, and the
// section. The bare settings URL opens the first of them.
import { computed, watchEffect } from "vue";
import { useRoute, useRouter } from "vue-router";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import { provideEnterprise, SECTIONS } from "@/lib/enterprise";
import { param } from "@/lib/links";
import { ApiError } from "@/lib/load";
import { session } from "@/lib/session";

const route = useRoute();
const router = useRouter();
const slug = computed(() => param(route.params.enterprise));
const mine = computed(() => session.user?.enterprise === slug.value && session.user.kind === "user");
const can = (p: string) => mine.value && !!session.user?.enterprise_permissions.includes(p);
provideEnterprise({ slug, can });

const sections = computed(() => SECTIONS.filter((s) => s.perms.some(can)));
const section = computed(() => (route.meta.section as string | undefined) ?? "");
const allowed = computed(() => sections.value.some((s) => s.key === section.value));
watchEffect(() => {
  if (route.name === "enterprise" && sections.value[0]) void router.replace({ name: `enterprise-${sections.value[0].key}`, params: { enterprise: slug.value } });
});
const denied = new ApiError(403, { title: "Forbidden", detail: "You can't change this enterprise's settings." });
</script>

<template>
  <div class="container page stack">
    <header>
      <h1 class="h1">{{ slug }}<span class="muted"> · Enterprise settings</span></h1>
    </header>
    <ErrorState v-if="!sections.length" :error="denied" />
    <div v-else class="settings-layout">
      <nav class="settings-nav" aria-label="Enterprise settings">
        <RouterLink
          v-for="s in sections"
          :key="s.key"
          :to="{ name: `enterprise-${s.key}`, params: { enterprise: slug } }"
          :class="{ on: section === s.key }"
          :aria-current="section === s.key ? 'page' : undefined"
        >
          <Icon :name="s.icon" />{{ s.label }}
        </RouterLink>
      </nav>
      <div class="settings-main">
        <RouterView v-if="allowed" />
        <ErrorState v-else-if="route.name !== 'enterprise'" :error="denied" />
      </div>
    </div>
  </div>
</template>

<style scoped>
.h1 {
  margin: 0;
  font-size: var(--font-size-h2);
  font-weight: normal;
}
</style>
