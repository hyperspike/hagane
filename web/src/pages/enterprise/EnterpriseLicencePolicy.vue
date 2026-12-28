<script setup lang="ts">
// Enterprise settings › Licence policy: what the licences of every
// repository's dependencies may be (getEnterpriseLicencePolicy). Orgs'
// own policies apply too, and the stricter wins.
import { api } from "@/api/client";
import type { SetLicencePolicy } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import LicencePolicyEditor from "@/components/licences/LicencePolicyEditor.vue";
import Loading from "@/components/Loading.vue";
import { useEnterprise } from "@/lib/enterprise";
import { call, useLoad } from "@/lib/load";
import { done } from "@/lib/mutate";

const { slug, can } = useEnterprise();
const path = () => ({ params: { path: { enterprise: slug.value } } });
const policy = useLoad(slug, () => call(api.GET("/enterprises/{enterprise}/licence-policy", path())));
async function save(body: SetLicencePolicy, finish: (err?: unknown) => void) {
  try {
    policy.data = await call(api.PUT("/enterprises/{enterprise}/licence-policy", { ...path(), body }));
    finish();
  } catch (e) {
    finish(e);
  }
}
async function remove(finish: (err?: unknown) => void) {
  try {
    await done(api.DELETE("/enterprises/{enterprise}/licence-policy", path()));
    policy.data = await call(api.GET("/enterprises/{enterprise}/licence-policy", path()));
    finish();
  } catch (e) {
    finish(e);
  }
}
</script>

<template>
  <ErrorState v-if="policy.error" :error="policy.error" />
  <Loading v-else-if="!policy.data" />
  <LicencePolicyEditor v-else :policy="policy.data" level="enterprise" :can-write="can('enterprise.rulesets.write')" @save="save" @remove="remove" />
</template>
