<script setup lang="ts">
// Org settings › Runners: runners for every repository in the org.
import { computed } from "vue";
import RunnersPanel from "@/components/RunnersPanel.vue";
import ScaleSetsPanel from "@/components/ScaleSetsPanel.vue";
import { useOrg } from "@/lib/org";
import { orgRunners } from "@/lib/runnerScope";

const { login } = useOrg();
const scope = computed(() => orgRunners(login.value));
</script>

<template>
  <div class="stack">
    <RunnersPanel :scope="scope" :scope-key="login" noun="organization" />
    <ScaleSetsPanel :scope="scope" :scope-key="login" noun="organization" />
  </div>
</template>

<style scoped>
.stack {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
}
</style>
