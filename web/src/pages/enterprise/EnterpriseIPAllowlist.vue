<script setup lang="ts">
// Enterprise settings › IP allowlist, which holds for every org of it.
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import IPAllowlistEditor from "@/components/IPAllowlistEditor.vue";
import { useEnterprise } from "@/lib/enterprise";
import { call, useLoad } from "@/lib/load";

const { slug, can } = useEnterprise();
const list = useLoad(slug, () => call(api.GET("/enterprises/{enterprise}/ip-allowlist", { params: { path: { enterprise: slug.value } } })));
const save = (body: components["schemas"]["IPAllowlist"]) =>
  call(api.PUT("/enterprises/{enterprise}/ip-allowlist", { params: { path: { enterprise: slug.value } }, body }));
</script>

<template>
  <IPAllowlistEditor of="enterprise" :list="list.data" :error="list.error" :can-write="can('enterprise.ipallowlist.write')" :save="save" />
</template>
