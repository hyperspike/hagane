<script setup lang="ts">
// Settings › Webhooks › one hook (or a new one), for a repo.
import { computed } from "vue";
import { useRoute } from "vue-router";
import HookEditor from "@/components/hooks/HookEditor.vue";
import { repoHooks } from "@/lib/hookScope";
import { param } from "@/lib/links";
import { useRepo } from "@/lib/repo";

const route = useRoute();
const { ref: repoRef, repo } = useRepo();
const scope = computed(() => repoHooks(repoRef.value));
const id = computed(() => (route.name === "settings-hook" ? param(route.params.id) : ""));
const canWrite = computed(() => !repo.data?.archived && !!repo.data?.viewer_permissions?.includes("repo.webhooks.write"));
</script>

<template>
  <HookEditor :scope="scope" :scope-key="`${repoRef.owner}/${repoRef.repo}`" :id="id" :can-write="canWrite" />
</template>
