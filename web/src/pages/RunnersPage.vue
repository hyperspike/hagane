<script setup lang="ts">
// Settings › Runners, for a repo.
import { computed } from "vue";
import RunnersPanel from "@/components/RunnersPanel.vue";
import { useRepo } from "@/lib/repo";
import { repoRunners } from "@/lib/runnerScope";

const { ref: repoRef } = useRepo();
const scope = computed(() => repoRunners(repoRef.value));
</script>

<template>
  <RunnersPanel :scope="scope" :scope-key="`${repoRef.owner}/${repoRef.repo}`" noun="repository" />
</template>
