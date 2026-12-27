<script setup lang="ts">
// Org settings › Autolinks (D11).
import Autolinks from "@/components/Autolinks.vue";
import { useOrg } from "@/lib/org";

const { login, can } = useOrg();
</script>

<template>
  <Autolinks :org="login" :can-write="can('org.autolinks.write')" />
</template>
