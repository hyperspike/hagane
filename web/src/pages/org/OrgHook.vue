<script setup lang="ts">
// Org settings › Webhooks › one hook (or a new one).
import { computed } from "vue";
import { useRoute } from "vue-router";
import HookEditor from "@/components/hooks/HookEditor.vue";
import { orgHooks } from "@/lib/hookScope";
import { param } from "@/lib/links";
import { useOrg } from "@/lib/org";

const route = useRoute();
const { login, can } = useOrg();
const scope = computed(() => orgHooks(login.value));
const id = computed(() => (route.name === "org-hook" ? param(route.params.id) : ""));
</script>

<template>
  <HookEditor :scope="scope" :scope-key="login" :id="id" :can-write="can('org.webhooks.write')" />
</template>
