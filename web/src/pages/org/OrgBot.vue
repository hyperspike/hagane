<script setup lang="ts">
// Org settings › Bots › one bot, and its outside agent.
import { computed } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import BotEditor from "@/components/bots/BotEditor.vue";
import WagBinding from "@/components/WagBinding.vue";
import { orgBots } from "@/lib/botScope";
import { param } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { useOrg } from "@/lib/org";

const route = useRoute();
const { login, can } = useOrg();
const scope = computed(() => orgBots(login.value));
const bot = computed(() => param(route.params.login));
const round = computed(() => `${login.value}/${bot.value}`);
const loaded = useLoad(round, () => call(api.GET("/orgs/{org}/bots/{login}", { params: { path: { org: login.value, login: bot.value } } })));
const reload = async () => (loaded.data = await call(api.GET("/orgs/{org}/bots/{login}", { params: { path: { org: login.value, login: bot.value } } })));
</script>

<template>
  <div class="stack">
    <BotEditor :key="bot" :scope="scope" :login="bot" :can-write="can('org.bots.write')" />
    <WagBinding v-if="loaded.data" kind="bot" :org="login" :login="bot" :binding="loaded.data.wag" :can-manage="can('org.bots.write')" @changed="reload" />
  </div>
</template>
