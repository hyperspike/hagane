<script setup lang="ts">
// Settings › Runners, for a repo.
import { computed } from "vue";
import RunnersPanel from "@/components/RunnersPanel.vue";
import ScaleSetsPanel from "@/components/ScaleSetsPanel.vue";
import { useRepo } from "@/lib/repo";
import { repoRunners } from "@/lib/runnerScope";

const { ref: repoRef } = useRepo();
const scope = computed(() => repoRunners(repoRef.value));
</script>

<template>
  <div class="stack">
    <RunnersPanel :scope="scope" :scope-key="`${repoRef.owner}/${repoRef.repo}`" noun="repository" />
    <ScaleSetsPanel :scope="scope" :scope-key="`${repoRef.owner}/${repoRef.repo}`" noun="repository" />
  </div>
</template>

<style scoped>
.stack {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
}
</style>
