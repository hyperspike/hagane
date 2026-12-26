<script setup lang="ts">
// Where GitLab sends the browser back once its application is authorized,
// with a code that works once. The server takes it from the session that
// began only.
import { onMounted, ref } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import Loading from "@/components/Loading.vue";
import { useEnterprise } from "@/lib/enterprise";
import { call } from "@/lib/load";
import { failure } from "@/lib/mutate";

const { slug } = useEnterprise();
const route = useRoute();
const router = useRouter();
const error = ref("");
onMounted(async () => {
  const { code, state } = route.query;
  // Out of the address bar and the history, whatever comes of it.
  await router.replace({ query: {} });
  if (typeof code !== "string" || typeof state !== "string") {
    error.value =
      "GitLab sent no code. The application wasn't authorized, or this page was reloaded.";
    return;
  }
  try {
    const c = await call(
      api.POST("/enterprises/{enterprise}/import-gitlab-oauth/finish", {
        params: { path: { enterprise: slug.value } },
        body: { code, state },
      }),
    );
    await router.replace({
      name: "enterprise-import",
      params: { enterprise: slug.value, id: c.id },
    });
  } catch (e) {
    error.value = failure(e);
  }
});
</script>

<template>
  <section class="box" aria-labelledby="igl-h">
    <h2 id="igl-h" class="box-header hh">Connecting GitLab</h2>
    <Loading v-if="!error" />
    <div v-else class="box-body">
      <p class="text-danger" role="alert">{{ error }}</p>
      <p class="small secondary">
        If GitLab shows Hagane under your authorized applications, revoke it
        there before you begin again.
      </p>
      <RouterLink
        :to="{ name: 'enterprise-import-new', params: { enterprise: slug } }"
        class="btn"
        >Begin again</RouterLink
      >
    </div>
  </section>
</template>

<style scoped>
.hh {
  margin: 0;
  font-size: var(--font-size-base);
}
</style>
