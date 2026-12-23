<script setup lang="ts">
// Org settings › IP allowlist.
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import IPAllowlistEditor from "@/components/IPAllowlistEditor.vue";
import { call, useLoad } from "@/lib/load";
import { useOrg } from "@/lib/org";

const { login, can } = useOrg();
const list = useLoad(login, () => call(api.GET("/orgs/{org}/ip-allowlist", { params: { path: { org: login.value } } })));
const save = (body: components["schemas"]["IPAllowlist"]) => call(api.PUT("/orgs/{org}/ip-allowlist", { params: { path: { org: login.value } }, body }));
</script>

<template>
  <IPAllowlistEditor of="organization" :list="list.data" :error="list.error" :can-write="can('org.ipallowlist.write')" :save="save" />
</template>
