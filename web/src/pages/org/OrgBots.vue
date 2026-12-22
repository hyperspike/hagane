<script setup lang="ts">
// Org settings › Bots: the org's service identities, and making one. A bot
// is a member of the org and gets access as anyone does, through teams and
// collaborator roles.
import { computed } from "vue";
import BotList from "@/components/bots/BotList.vue";
import { orgBots } from "@/lib/botScope";
import { useOrg } from "@/lib/org";

const { login, can } = useOrg();
const scope = computed(() => orgBots(login.value));
</script>

<template>
  <BotList :scope="scope" :can-write="can('org.bots.write')" />
</template>
