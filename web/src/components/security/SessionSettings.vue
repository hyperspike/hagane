<script setup lang="ts">
// An enterprise's session settings (docs/design/step-up-ssf-dbsc.md): how
// recent a sign-in a risky operation needs, and whether sessions are bound
// to the browser's device (DBSC).
import { reactive, ref, watch } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";

const props = defineProps<{ enterprise: string; write: boolean }>();
const path = () => ({ params: { path: { enterprise: props.enterprise } } });
const settings = useLoad(
  () => props.enterprise,
  () => call(api.GET("/enterprises/{enterprise}/session-settings", path())),
);
const form = reactive({ minutes: 15, dbsc: false });
watch(
  () => settings.data,
  (s) => {
    if (s) Object.assign(form, { minutes: Math.round(s.step_up_max_age / 60), dbsc: s.device_bound_sessions });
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
    settings.data = await call(
      api.PATCH("/enterprises/{enterprise}/session-settings", { ...path(), body: { step_up_max_age: Math.round(form.minutes * 60), device_bound_sessions: form.dbsc } }),
    );
    saved.value = true;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <section class="box" aria-labelledby="sess-h">
    <header class="box-header"><h3 id="sess-h" class="h">Sessions</h3></header>
    <ErrorState v-if="settings.error" :error="settings.error" />
    <Loading v-else-if="!settings.data" />
    <form v-else class="box-body stack" @submit.prevent="save">
      <fieldset :disabled="busy || !write" class="plain stack">
        <div class="field">
          <label for="sess-age" class="label">Risky actions need a sign-in within</label>
          <div class="field-row"><input id="sess-age" v-model.number="form.minutes" class="input num" type="number" min="1" max="1440" /> minutes</div>
          <p class="small secondary">
            Such as making a token or key, deleting a repository, or changing who may sign in. Past this, people sign in again at their identity provider to
            go on.
          </p>
        </div>
        <div class="field">
          <label class="choice"><input v-model="form.dbsc" type="checkbox" /> Bind sessions to the device they signed in on</label>
          <p class="small secondary">
            Browsers with Device Bound Session Credentials keep a key in the device's hardware, and a session works only with a short-lived cookie renewed with
            it, so a session cookie copied off the device is no use. Other browsers are unaffected.
          </p>
        </div>
        <div v-if="write" class="form-actions">
          <button type="submit" class="btn btn-primary">Save</button>
          <span v-if="saved" class="small text-success" role="status">Saved.</span>
        </div>
        <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
      </fieldset>
    </form>
  </section>
</template>

<style scoped>
.plain {
  margin: 0;
  border: 0;
  padding: 0;
  min-width: 0;
}

.num {
  width: 6rem;
}

.field-row {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.choice {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  font-weight: normal;
}
</style>
