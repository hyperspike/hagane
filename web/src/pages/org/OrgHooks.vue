<script setup lang="ts">
// Org settings › Webhooks: hooks for every repo's events in the org.
import { computed } from "vue";
import HookList from "@/components/hooks/HookList.vue";
import { orgHooks } from "@/lib/hookScope";
import { useOrg } from "@/lib/org";

const { login, can } = useOrg();
const scope = computed(() => orgHooks(login.value));
</script>

<template>
  <HookList :scope="scope" :scope-key="login" :can-write="can('org.webhooks.write')" />
</template>
