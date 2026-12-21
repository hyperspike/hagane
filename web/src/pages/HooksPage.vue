<script setup lang="ts">
// Settings › Webhooks, for a repo.
import { computed } from "vue";
import HookList from "@/components/hooks/HookList.vue";
import { repoHooks } from "@/lib/hookScope";
import { useRepo } from "@/lib/repo";

const { ref: repoRef, repo } = useRepo();
const scope = computed(() => repoHooks(repoRef.value));
const canWrite = computed(() => !repo.data?.archived && !!repo.data?.viewer_permissions?.includes("repo.webhooks.write"));
</script>

<template>
  <HookList :scope="scope" :scope-key="`${repoRef.owner}/${repoRef.repo}`" :can-write="canWrite" />
</template>
