<script setup lang="ts">
// Org settings › Licence policy: what the licences of the org's
// repositories' dependencies may be (getOrgLicencePolicy), beside the
// enterprise's, which applies too.
import { api } from "@/api/client";
import type { SetLicencePolicy } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import LicencePolicyEditor from "@/components/licences/LicencePolicyEditor.vue";
import Loading from "@/components/Loading.vue";
import { call, useLoad } from "@/lib/load";
import { done } from "@/lib/mutate";
import { useOrg } from "@/lib/org";

const { login, can } = useOrg();
const path = () => ({ params: { path: { org: login.value } } });
const policy = useLoad(login, () => call(api.GET("/orgs/{org}/licence-policy", path())));
async function save(body: SetLicencePolicy, finish: (err?: unknown) => void) {
  try {
    policy.data = await call(api.PUT("/orgs/{org}/licence-policy", { ...path(), body }));
    finish();
  } catch (e) {
    finish(e);
  }
}
async function remove(finish: (err?: unknown) => void) {
  try {
    await done(api.DELETE("/orgs/{org}/licence-policy", path()));
    policy.data = await call(api.GET("/orgs/{org}/licence-policy", path()));
    finish();
  } catch (e) {
    finish(e);
  }
}
</script>

<template>
  <ErrorState v-if="policy.error" :error="policy.error" />
  <Loading v-else-if="!policy.data" />
  <LicencePolicyEditor v-else :policy="policy.data" level="org" :can-write="can('org.rulesets.write')" @save="save" @remove="remove" />
</template>
