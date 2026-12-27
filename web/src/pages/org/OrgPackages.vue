<script setup lang="ts">
// Org settings › Packages: the default retention rules of the org's repos
// that have none of their own (getOrgPackageSettings, setOrgPackageSettings),
// and the dependency proxy's upstreams.
import { ref, watch } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import ProxyUpstreams from "@/components/settings/ProxyUpstreams.vue";
import RetentionFields from "@/components/settings/RetentionFields.vue";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { useOrg } from "@/lib/org";
import type { TagRule } from "@/lib/packages";

type Retention = { untagged_days?: number; tags?: TagRule[] };
const { login, can } = useOrg();
const settings = useLoad(login, () => call(api.GET("/orgs/{org}/package-settings", { params: { path: { org: login.value } } })));
const rules = ref<Retention>({});
const rulesError = ref("");
watch(
  () => settings.data,
  (s) => s && (rules.value = s.retention),
  { immediate: true },
);
function changed(v: Retention, err: string) {
  rules.value = v;
  rulesError.value = err;
}
const state = ref({ busy: false, error: "", saved: false });
async function save() {
  state.value = { busy: true, error: "", saved: false };
  try {
    settings.data = await call(api.PUT("/orgs/{org}/package-settings", { params: { path: { org: login.value } }, body: { retention: rules.value } }));
    state.value.saved = true;
  } catch (e) {
    state.value.error = failure(e);
  } finally {
    state.value.busy = false;
  }
}
</script>

<template>
  <div class="stack">
    <ErrorState v-if="settings.error" :error="settings.error" />
    <Loading v-else-if="!settings.data" />
    <section v-else class="box" aria-labelledby="opk-h">
      <h2 id="opk-h" class="box-header h">Package retention</h2>
      <form class="box-body stack" @submit.prevent="save">
        <p class="small secondary">
          What goes by itself from the container registry of each repository of {{ login }} that has no rules of its own. Leave both empty and nothing is deleted
          by itself. Applied hourly to what's there already; a legal hold keeps everything, and each deletion is in the audit log.
        </p>
        <RetentionFields id="org-retention" :value="settings.data.retention" @change="changed" />
        <div v-if="can('org.packages.write')" class="form-actions">
          <button type="submit" class="btn btn-primary" :disabled="state.busy || !!rulesError">{{ state.busy ? "Saving…" : "Save" }}</button>
          <span v-if="state.saved" class="text-success" role="status">Saved.</span>
          <span v-if="state.error" class="text-danger" role="alert">{{ state.error }}</span>
        </div>
      </form>
    </section>
    <ProxyUpstreams v-if="can('org.packages.read')" :org="login" :can-write="can('org.packages.write')" />
  </div>
</template>
