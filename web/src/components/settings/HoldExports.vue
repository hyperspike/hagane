<script setup lang="ts">
// A legal hold's exports of direct conversations (E4): asked for with a
// reason by those who place holds, written in the background in the org
// export's format, kept 7 days, every request and download audited.
import { computed, onUnmounted, reactive, ref, watch } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import type { HoldExport } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { bytes, plural } from "@/lib/format";
import { exportState, holdPartURL } from "@/lib/exports";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";

type Hold = components["schemas"]["LegalHold"];
const props = defineProps<{ enterprise: string; hold: Hold; canWrite: boolean }>();
const path = computed(() => ({ enterprise: props.enterprise, hold_id: props.hold.id }));
const list = () => call(api.GET("/enterprises/{enterprise}/legal-holds/{hold_id}/exports", { params: { path: path.value } }));
const exports = useLoad(path, list);
async function refresh() {
  try {
    exports.data = await list();
  } catch {
    // The next look tries again.
  }
}
const working = computed(() => (exports.data?.items ?? []).some((x) => x.state === "queued" || x.state === "running"));
let timer: ReturnType<typeof setInterval> | undefined;
watch(
  working,
  (w) => {
    clearInterval(timer);
    timer = w ? setInterval(() => refresh(), 5000) : undefined;
  },
  { immediate: true },
);
onUnmounted(() => clearInterval(timer));

// An enterprise hold keeps everyone's: the export names whose.
const named = computed(() => props.hold.scope === "enterprise");
const asking = ref(false);
const form = reactive({ reason: "", custodians: "" });
const busy = ref(false);
const error = ref("");
async function ask() {
  error.value = "";
  busy.value = true;
  try {
    const custodians = form.custodians
      .split(/[\s,]+/)
      .map((l) => l.replace(/^@/, ""))
      .filter(Boolean);
    await call(
      api.POST("/enterprises/{enterprise}/legal-holds/{hold_id}/exports", {
        params: { path: path.value },
        body: { reason: form.reason.trim(), ...(named.value ? { custodians } : {}) },
      }),
    );
    Object.assign(form, { reason: "", custodians: "" });
    asking.value = false;
    await refresh();
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const confirming = ref("");
async function remove(x: HoldExport) {
  if (confirming.value !== x.id) {
    confirming.value = x.id;
    return;
  }
  error.value = "";
  try {
    await done(api.DELETE("/enterprises/{enterprise}/legal-holds/{hold_id}/exports/{export_id}", { params: { path: { ...path.value, export_id: x.id } } }));
    confirming.value = "";
    await refresh();
  } catch (e) {
    error.value = failure(e);
  }
}
</script>

<template>
  <div class="hx">
    <div class="bar">
      <p class="small strong">Direct conversations</p>
      <button v-if="canWrite && !hold.released_at && !asking" type="button" class="btn btn-small" :disabled="working" @click="(asking = true), (error = '')">
        <Icon name="archive" />Export them
      </button>
    </div>
    <form v-if="asking" class="stack-sm" :aria-label="`Export the direct conversations this hold keeps`" @submit.prevent="ask">
      <p class="small secondary">
        Every direct conversation {{ named ? "the people you name are" : `${hold.user} is` }} or was in, with deleted messages, edits and files. Nobody else reads
        direct conversations in Hagane: this is recorded in the audit log with your reason, and so is each download.
      </p>
      <div v-if="named" class="field">
        <label :for="`hx-who-${hold.id}`">Whose</label>
        <input :id="`hx-who-${hold.id}`" v-model="form.custodians" class="input mono" required autocomplete="off" spellcheck="false" placeholder="login, login" />
        <p class="help small secondary">Up to 100 logins, separated by commas or spaces.</p>
      </div>
      <div class="field">
        <label :for="`hx-why-${hold.id}`">Reason</label>
        <textarea :id="`hx-why-${hold.id}`" v-model="form.reason" class="input" rows="2" required maxlength="1000" />
        <p class="help small secondary">The matter or request it's for.</p>
      </div>
      <div class="field-row">
        <button type="submit" class="btn btn-primary" :disabled="busy || !form.reason.trim()">Export</button>
        <button type="button" class="btn" @click="asking = false">Cancel</button>
      </div>
    </form>
    <p v-if="error" class="small text-danger" role="alert">{{ error }}</p>
    <ErrorState v-if="exports.error" :error="exports.error" />
    <Loading v-else-if="!exports.data" />
    <ul v-else-if="exports.data.items.length" class="list">
      <li v-for="x in exports.data.items" :key="x.id" class="item">
        <div class="bar">
          <p class="small">
            <span class="strong">{{ exportState(x) }}</span> · {{ x.custodians.join(", ") }}<template v-if="x.counts.conversations != null">
              · {{ plural(x.counts.conversations, "conversation") }}</template
            >
          </p>
          <button v-if="canWrite && x.state !== 'deleted'" type="button" class="btn btn-small" :class="{ 'btn-danger': confirming === x.id }" @click="remove(x)">
            <Icon name="trash" />{{ confirming === x.id ? "Delete it" : x.state === "running" || x.state === "queued" ? "Stop" : "Delete" }}
          </button>
        </div>
        <p class="small">{{ x.reason }}</p>
        <p class="small secondary">
          By {{ x.requested_by?.login ?? "someone since deleted" }} <RelTime :at="x.created_at" /><template v-if="x.bytes"> · {{ bytes(x.bytes) }}</template
          ><template v-if="x.expires_at && x.state === 'finished'"> · kept until <RelTime :at="x.expires_at" /></template>
        </p>
        <p v-if="x.error" class="small text-danger">{{ x.error }}</p>
        <ul v-if="canWrite && x.parts.length" class="list parts">
          <li v-for="p in x.parts" :key="p.n">
            <a :href="holdPartURL(enterprise, hold.id, x.id, p.n)" class="small" download><Icon name="download" :size="12" /> Part {{ p.n }} of {{ x.parts.length }}</a>
            <span class="small secondary"> · {{ bytes(p.size) }} · <code class="sum" :title="p.sha256">SHA-256 {{ p.sha256.slice(0, 12) }}…</code></span>
          </li>
        </ul>
      </li>
    </ul>
  </div>
</template>

<style scoped>
.hx {
  margin-top: var(--space-2);
  padding-top: var(--space-2);
  border-top: var(--border-width) solid var(--color-border-subtle);
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.hx p {
  margin: 0;
}

.bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-3);
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.item + .item {
  margin-top: var(--space-2);
}

.parts {
  margin-top: var(--space-1);
}

.sum {
  font-size: inherit;
}
</style>
