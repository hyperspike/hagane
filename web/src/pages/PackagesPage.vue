<script setup lang="ts">
// A repo's packages: the images and other artifacts pushed to it, and how
// to push one.
import { computed } from "vue";
import { api } from "@/api/client";
import CopyLine from "@/components/CopyLine.vue";
import PackageList from "@/components/PackageList.vue";
import { call } from "@/lib/load";
import { usePaged } from "@/lib/paged";
import { useRepo } from "@/lib/repo";

const { ref: repoRef, repo } = useRepo();
const list = usePaged(
  () => JSON.stringify(repoRef.value),
  (cursor) => call(api.GET("/repos/{owner}/{repo}/packages", { params: { path: repoRef.value, query: { limit: 30, ...(cursor ? { cursor } : {}) } } })),
);
const name = computed(() => repo.data?.package_name ?? "");
const canPush = computed(() => !!name.value && !repo.data?.archived && !!repo.data?.viewer_permissions?.includes("repo.packages.write"));
</script>

<template>
  <div class="container page stack">
    <h1 class="h1">Packages</h1>
    <PackageList :packages="list" empty="No packages yet. Container images, Helm charts and other OCI artifacts pushed to this repository are listed here." />
    <section v-if="canPush" class="box" aria-labelledby="push-h">
      <h2 id="push-h" class="box-header h">Push an image</h2>
      <div class="pad">
        <p class="small secondary">
          Sign in with any username, and an <RouterLink :to="{ name: 'user-tokens' }">API token</RouterLink> that has packages:write as the password. A workflow's own
          token works when its job has <span class="mono">permissions: {packages: write}</span>.
        </p>
        <CopyLine label="Sign in" :text="`docker login ${name.split('/')[0]}`" />
        <CopyLine label="Push" :text="`docker push ${name}:TAG`" />
        <p class="small secondary">For more than one image, add a name: <span class="mono">{{ name }}/NAME:TAG</span>.</p>
      </div>
    </section>
  </div>
</template>

<style scoped>
.h1 {
  margin: 0;
  font-size: var(--font-size-h2);
}

.h {
  margin: 0;
  font-size: var(--font-size-body);
}

.pad {
  display: grid;
  gap: var(--space-2);
  padding: var(--space-3) var(--space-4);
}

.pad p {
  margin: 0;
}
</style>
