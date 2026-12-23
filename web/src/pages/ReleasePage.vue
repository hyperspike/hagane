<script setup lang="ts">
// One release, by its tag; with repo.releases.write, to edit or delete.
import { computed, ref } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import ReleaseView from "@/components/ReleaseView.vue";
import { editReleaseLink, param, releasesLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { useRepo } from "@/lib/repo";

const route = useRoute();
const router = useRouter();
const { ref: repoRef, repo } = useRepo();
const tag = computed(() => param(route.params.tag));
const release = useLoad(
  () => [repoRef.value, tag.value],
  () => call(api.GET("/repos/{owner}/{repo}/tags/{tag}/release", { params: { path: { ...repoRef.value, tag: tag.value }, query: { render: "html" } } })),
);
const canWrite = computed(() => !repo.data?.archived && !!repo.data?.viewer_permissions?.includes("repo.releases.write"));
const confirming = ref(false);
const busy = ref(false);
const error = ref("");
async function remove() {
  busy.value = true;
  error.value = "";
  try {
    await done(api.DELETE("/repos/{owner}/{repo}/releases/{release_id}", { params: { path: { ...repoRef.value, release_id: release.data!.id } } }));
    await router.push(releasesLink(repoRef.value));
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div class="container page stack">
    <p class="small crumb"><RouterLink :to="releasesLink(repoRef)"><Icon name="arrow-left" /> All releases</RouterLink></p>
    <ErrorState v-if="release.error" :error="release.error" />
    <Loading v-else-if="!release.data" />
    <template v-else>
      <div v-if="confirming" class="box ask" role="alertdialog" aria-label="Delete the release">
        <p>
          Delete this release{{ release.data.assets.length ? " and its files" : "" }}?
          <template v-if="!release.data.draft">The tag <span class="mono">{{ release.data.tag }}</span> stays.</template>
        </p>
        <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="remove">Delete release</button>
        <button type="button" class="btn btn-small" @click="confirming = false">Keep it</button>
      </div>
      <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
      <ReleaseView :repo="repoRef" :release="release.data" heading="h1">
        <template v-if="canWrite">
          <RouterLink :to="editReleaseLink(repoRef, release.data.tag)" class="btn btn-small">Edit</RouterLink>
          <button type="button" class="btn btn-small" @click="confirming = true">Delete</button>
        </template>
      </ReleaseView>
    </template>
  </div>
</template>

<style scoped>
.crumb {
  margin: 0;
}

.ask {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
  padding: var(--space-3) var(--space-4);
}

.ask p {
  flex: 1;
  margin: 0;
}
</style>
