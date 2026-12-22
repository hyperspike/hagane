<script setup lang="ts">
// Org settings › Runners: runners for every repository in the org.
import { computed } from "vue";
import RunnersPanel from "@/components/RunnersPanel.vue";
import { useOrg } from "@/lib/org";
import { orgRunners } from "@/lib/runnerScope";

const { login } = useOrg();
const scope = computed(() => orgRunners(login.value));
</script>

<template>
  <RunnersPanel :scope="scope" :scope-key="login" noun="organization" />
</template>
