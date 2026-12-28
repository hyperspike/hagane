<script setup lang="ts">
// Org settings › Hidden from agents: patterns for every repo of the org.
import AgentHiddenPaths from "@/components/AgentHiddenPaths.vue";
import { useOrg } from "@/lib/org";

const { login } = useOrg();
</script>

<template>
  <AgentHiddenPaths :org="login" />
</template>
