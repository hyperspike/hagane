<script setup lang="ts">
// Enterprise settings › Bots: the enterprise's own service identities.
import { computed } from "vue";
import BotList from "@/components/bots/BotList.vue";
import { enterpriseBots } from "@/lib/botScope";
import { useEnterprise } from "@/lib/enterprise";

const { slug, can } = useEnterprise();
const scope = computed(() => enterpriseBots(slug.value));
</script>

<template>
  <BotList :scope="scope" :can-write="can('enterprise.bots.write')" />
</template>
