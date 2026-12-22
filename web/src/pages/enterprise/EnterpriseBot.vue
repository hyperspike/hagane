<script setup lang="ts">
// Enterprise settings › Bots › one bot.
import { computed } from "vue";
import { useRoute } from "vue-router";
import BotEditor from "@/components/bots/BotEditor.vue";
import { enterpriseBots } from "@/lib/botScope";
import { useEnterprise } from "@/lib/enterprise";
import { param } from "@/lib/links";

const route = useRoute();
const { slug, can } = useEnterprise();
const scope = computed(() => enterpriseBots(slug.value));
const bot = computed(() => param(route.params.login));
</script>

<template>
  <BotEditor :key="bot" :scope="scope" :login="bot" :can-write="can('enterprise.bots.write')" />
</template>
