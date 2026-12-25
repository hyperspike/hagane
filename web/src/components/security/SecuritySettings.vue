<script setup lang="ts">
// An enterprise's signal settings: how long signals are kept, how much of
// an address's place is looked up, what org owners see, and works-council
// mode.
import { reactive, ref, watch } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";

type Settings = components["schemas"]["SignalSettings"];

const props = defineProps<{ slug: string; canWrite: boolean }>();
const emit = defineEmits<{ changed: [Settings] }>();
const settings = useLoad(
  () => props.slug,
  () => call(api.GET("/enterprises/{enterprise}/signals/settings", { params: { path: { enterprise: props.slug } } })),
);
const form = reactive({ retention_days: 90, geo: "off" as Settings["geo"], org_owners_see_addresses: true, per_person_views: true });
watch(
  () => settings.data,
  (s) => {
    if (s) Object.assign(form, { retention_days: s.retention_days, geo: s.geo, org_owners_see_addresses: s.org_owners_see_addresses, per_person_views: s.per_person_views });
  },
  { immediate: true },
);
const busy = ref(false);
const error = ref("");
const saved = ref(false);
async function save() {
  busy.value = true;
  error.value = "";
  saved.value = false;
  try {
    const s = await call(api.PATCH("/enterprises/{enterprise}/signals/settings", { params: { path: { enterprise: props.slug } }, body: { ...form } }));
    settings.data = s;
    saved.value = true;
    emit("changed", s);
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <section class="box" aria-labelledby="ss-h">
    <header class="box-header"><h3 id="ss-h" class="h">Settings</h3></header>
    <ErrorState v-if="settings.error" :error="settings.error" />
    <Loading v-else-if="!settings.data" />
    <form v-else class="box-body stack" @submit.prevent="save">
      <div class="field">
        <label for="ss-days" class="label">Keep signals for</label>
        <div class="field-row">
          <input id="ss-days" v-model.number="form.retention_days" class="input num" type="number" min="30" max="3650" :disabled="!canWrite" /> days
        </div>
      </div>
      <fieldset class="field">
        <legend class="label">Where addresses are</legend>
        <label class="choice"><input v-model="form.geo" type="radio" value="off" :disabled="!canWrite" /> The provider only (ASN)</label>
        <label class="choice"><input v-model="form.geo" type="radio" value="country" :disabled="!canWrite || !settings.data.geo_database" /> And the country</label>
        <label class="choice"><input v-model="form.geo" type="radio" value="city" :disabled="!canWrite || !settings.data.geo_database" /> And the city</label>
        <p v-if="!settings.data.asn_database" class="small secondary">This forge has no ASN database, so places are networks.</p>
        <p v-else-if="!settings.data.geo_database" class="small secondary">This forge has no geo database: countries and cities need one.</p>
      </fieldset>
      <label class="choice">
        <input v-model="form.org_owners_see_addresses" type="checkbox" :disabled="!canWrite" />
        Org owners see the addresses in their org's signals
      </label>
      <div class="field">
        <label class="choice">
          <input v-model="form.per_person_views" type="checkbox" :disabled="!canWrite" />
          Owners see people's activity and where they work from
        </label>
        <p class="small secondary">
          Off is works-council mode: owners see findings only, a finding's evidence only when they open it, and each opening goes in the audit
          log. Everyone still sees their own security page.
        </p>
      </div>
      <p class="small secondary">
        To send signals and findings to a SIEM, add their classes to a stream in
        <RouterLink :to="{ name: 'enterprise-audit-storage', params: { enterprise: slug } }">Audit storage</RouterLink>.
      </p>
      <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
      <div v-if="canWrite" class="field-row">
        <button type="submit" class="btn btn-primary" :disabled="busy">Save</button>
        <span v-if="saved" class="small secondary" role="status">Saved.</span>
      </div>
    </form>
  </section>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.num {
  width: 7em;
}

fieldset {
  border: 0;
  margin: 0;
  padding: 0;
}
</style>
