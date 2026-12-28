<script setup lang="ts">
// Settings › Hidden from agents: the repo's patterns, on top of its org's.
import AgentHiddenPaths from "@/components/AgentHiddenPaths.vue";
import { useRepo } from "@/lib/repo";

const { ref: repoRef } = useRepo();
</script>

<template>
  <AgentHiddenPaths :org="repoRef.owner" :repo="repoRef.repo" />
</template>
