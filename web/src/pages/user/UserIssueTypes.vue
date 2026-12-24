<script setup lang="ts">
// Your settings › Issue types and fields: those of the repos you own. You
// have the defaults once you have a repo, or once you add one here.
import PlanningSettings from "@/components/planning/PlanningSettings.vue";
</script>

<template>
  <PlanningSettings :can-write="true" />
</template>
