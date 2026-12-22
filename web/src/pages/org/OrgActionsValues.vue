<script setup lang="ts">
// Org settings › Secrets and variables, for every repository in the org.
import { computed } from "vue";
import ValuesPanel from "@/components/actions/ValuesPanel.vue";
import { orgValues } from "@/lib/actionsValues";
import { useOrg } from "@/lib/org";

const { login } = useOrg();
const scope = computed(() => orgValues(login.value));
</script>

<template>
  <ValuesPanel :scope="scope" :scope-key="login" />
</template>
