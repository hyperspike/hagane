<script setup lang="ts">
// Org settings › Issue types and fields: what the org's repos' issues may
// be, and the values they may carry. The org's owners define them.
import PlanningSettings from "@/components/planning/PlanningSettings.vue";
import { useOrg } from "@/lib/org";

const { login, can } = useOrg();
</script>

<template>
  <PlanningSettings :org="login" :can-write="can('org.issues.types.write') && can('org.issues.fields.write')" />
</template>
