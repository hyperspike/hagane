<script setup lang="ts">
// Org settings › Bots › one bot.
import { computed } from "vue";
import { useRoute } from "vue-router";
import BotEditor from "@/components/bots/BotEditor.vue";
import { orgBots } from "@/lib/botScope";
import { param } from "@/lib/links";
import { useOrg } from "@/lib/org";

const route = useRoute();
const { login, can } = useOrg();
const scope = computed(() => orgBots(login.value));
const bot = computed(() => param(route.params.login));
</script>

<template>
  <BotEditor :key="bot" :scope="scope" :login="bot" :can-write="can('org.bots.write')" />
</template>
