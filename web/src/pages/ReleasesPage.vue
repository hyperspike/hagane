<script setup lang="ts">
// A repo's releases: its drafts, for those who can write them, then the
// newest.
import { computed } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import LoadMore from "@/components/LoadMore.vue";
import ReleaseView from "@/components/ReleaseView.vue";
import { editReleaseLink, newReleaseLink } from "@/lib/links";
import { call } from "@/lib/load";
import { usePaged } from "@/lib/paged";
import { useRepo } from "@/lib/repo";

const { ref: repoRef, repo } = useRepo();
const list = usePaged(
  () => JSON.stringify(repoRef.value),
  (cursor) => call(api.GET("/repos/{owner}/{repo}/releases", { params: { path: repoRef.value, query: { render: "html", limit: 10, ...(cursor ? { cursor } : {}) } } })),
);
const canWrite = computed(() => !repo.data?.archived && !!repo.data?.viewer_permissions?.includes("repo.releases.write"));
</script>

<template>
  <div class="container page stack">
    <div class="top">
      <h1 class="h1">Releases</h1>
      <RouterLink v-if="canWrite" :to="newReleaseLink(repoRef)" class="btn btn-primary btn-small"><Icon name="plus" />New release</RouterLink>
    </div>
    <ErrorState v-if="list.error" :error="list.error" />
    <Loading v-else-if="list.loading" />
    <p v-else-if="!list.items.length" class="box box-empty">No releases yet. A release is a tag with notes, and files to download.</p>
    <template v-else>
      <ReleaseView v-for="r in list.items" :key="r.id" :repo="repoRef" :release="r" heading="h2">
        <RouterLink v-if="canWrite" :to="editReleaseLink(repoRef, r.tag)" class="btn btn-small" :aria-label="`Edit ${r.title || r.tag}`">Edit</RouterLink>
      </ReleaseView>
      <LoadMore v-if="list.next" :loading="list.loadingMore" @more="list.more" />
    </template>
  </div>
</template>

<style scoped>
.top {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.h1 {
  margin: 0;
  font-size: var(--font-size-h2);
}
</style>
