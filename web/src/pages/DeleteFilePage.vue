<script setup lang="ts">
// Deleting one file from a branch, with its last contents to look at.
import { computed } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import CodeView from "@/components/CodeView.vue";
import CommitForm from "@/components/CommitForm.vue";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import { branchHead } from "@/lib/commitFiles";
import { bytes } from "@/lib/format";
import { blobLink, commitLink, param } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { useRepo } from "@/lib/repo";
import { linesOf } from "@/lib/text";

const route = useRoute();
const { ref: repoRef } = useRepo();
const gitRef = computed(() => param(route.params.ref));
const path = computed(() => param(route.params.path));
const data = useLoad(
  () => [repoRef.value, gitRef.value, path.value],
  async () => {
    const head = await branchHead(repoRef.value, gitRef.value);
    return { head, blob: await call(api.GET("/repos/{owner}/{repo}/blob", { params: { path: repoRef.value, query: { ref: head || gitRef.value, path: path.value } } })) };
  },
);
const lines = computed(() => {
  const f = data.data?.blob.file;
  return f && !f.binary && f.encoding === "utf-8" ? linesOf(f.content) : [];
});
</script>

<template>
  <div class="container page stack">
    <h1 class="h1">Delete <span class="mono">{{ path }}</span> <span class="secondary small">from <span class="mono">{{ gitRef }}</span></span></h1>
    <ErrorState v-if="data.error" :error="data.error" />
    <Loading v-else-if="!data.data" />
    <template v-else>
      <CommitForm
        :branch="gitRef"
        :head="data.data.head"
        :subject="`Delete ${path.slice(path.lastIndexOf('/') + 1)}`"
        blocked=""
        :changes="async () => [{ action: 'delete', path }]"
        :after="(c) => commitLink(repoRef, c)"
      >
        <template #cancel><RouterLink :to="blobLink(repoRef, gitRef, path)" class="btn">Cancel</RouterLink></template>
        <template #stale><a :href="$router.resolve(blobLink(repoRef, gitRef, path)).href" target="_blank" rel="noopener">See the file as it is now</a></template>
      </CommitForm>
      <section class="box" :aria-label="path">
        <h2 class="box-header h small">What will be deleted · {{ bytes(data.data.blob.file.size) }}</h2>
        <CodeView v-if="lines.length" :lines="lines" />
        <p v-else class="box-empty">Nothing to show as text.</p>
      </section>
    </template>
  </div>
</template>

<style scoped>
.h1 {
  margin: 0;
  font-size: var(--font-size-h2);
  font-weight: normal;
}

.h {
  margin: 0;
  font-weight: normal;
}
</style>
