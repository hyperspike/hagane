<script setup lang="ts">
// A file kept in Git LFS: how big it is, whether it was ever uploaded, and
// who has it locked.
import { computed } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { bytes } from "@/lib/format";
import { lfsURL, type LfsPointer } from "@/lib/lfs";
import type { RepoRef } from "@/lib/links";
import { call, useLoad } from "@/lib/load";

const props = defineProps<{ repo: RepoRef; path: string; pointer: LfsPointer }>();

const file = useLoad(
  () => [props.repo, props.path, props.pointer.oid],
  () => call(api.GET("/repos/{owner}/{repo}/lfs/{oid}", { params: { path: { ...props.repo, oid: props.pointer.oid }, query: { path: props.path } } })),
);
const missing = computed(() => file.error?.status === 404);
</script>

<template>
  <div class="box-empty lfs">
    <p v-if="missing" class="missing">
      This file is kept in Git LFS, but it was never uploaded here. Whoever has it can send it with <code>git lfs push --all origin</code>.
    </p>
    <ErrorState v-else-if="file.error" :error="file.error" />
    <Loading v-else-if="!file.data" />
    <template v-else>
      <p>Kept in Git LFS · {{ bytes(file.data.size) }}</p>
      <a :href="lfsURL(repo, pointer.oid, path)" class="btn" download><Icon name="download" />Download</a>
      <p v-if="file.data.lock" class="small"><Icon name="lock" /> Locked by {{ file.data.lock.owner }} <RelTime :at="file.data.lock.locked_at" /></p>
    </template>
  </div>
</template>

<style scoped>
.lfs {
  display: grid;
  gap: var(--space-3);
  justify-items: center;
}

.lfs p {
  margin: 0;
}
</style>
