<script setup lang="ts">
// An IP allowlist, an org's or its enterprise's: edited as a draft and
// saved whole, since a half-saved list could shut its owners out. The
// server refuses one left on that doesn't hold your own address; the form
// says so before you try.
import { computed, ref, watch } from "vue";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { contains, validCIDR } from "@/lib/cidr";
import type { ApiError } from "@/lib/load";
import { failure } from "@/lib/mutate";

type List = components["schemas"]["IPAllowlist"];
const props = defineProps<{
  /** "organization" or "enterprise", for the words. */
  of: string;
  list: List | undefined;
  error: ApiError | undefined;
  canWrite: boolean;
  save: (l: List) => Promise<List>;
}>();

const enabled = ref(false);
const rows = ref<{ cidr: string; description: string }[]>([]);
function reset(l?: List) {
  enabled.value = !!l?.enabled;
  rows.value = (l?.entries ?? []).map((e) => ({ cidr: e.cidr, description: e.description ?? "" }));
}
watch(() => props.list, reset, { immediate: true });
const yourIP = computed(() => props.list?.your_ip ?? "");
const filled = computed(() => rows.value.filter((r) => r.cidr.trim()));
const bad = computed(() => filled.value.filter((r) => !validCIDR(r.cidr.trim())));
const holdsYou = computed(() => !yourIP.value || filled.value.some((r) => validCIDR(r.cidr.trim()) && contains(r.cidr.trim(), yourIP.value)));
const dirty = computed(() => {
  const l = props.list;
  if (!l) return false;
  const a = JSON.stringify([l.enabled, l.entries.map((e) => [e.cidr, e.description ?? ""])]);
  return a !== JSON.stringify([enabled.value, filled.value.map((r) => [r.cidr.trim(), r.description.trim()])]);
});
const busy = ref(false);
const failed = ref("");
const saved = ref(false);
async function submit() {
  busy.value = true;
  failed.value = "";
  saved.value = false;
  try {
    reset(await props.save({ enabled: enabled.value, entries: filled.value.map((r) => ({ cidr: r.cidr.trim(), description: r.description.trim() })) }));
    saved.value = true;
  } catch (e) {
    failed.value = failure(e);
  } finally {
    busy.value = false;
  }
}
function addMine() {
  if (yourIP.value) rows.value.push({ cidr: yourIP.value, description: "My address" });
}
</script>

<template>
  <ErrorState v-if="error" :error="error" />
  <Loading v-else-if="!list" />
  <form v-else class="box" aria-labelledby="ipa-h" @submit.prevent="submit">
    <h2 id="ipa-h" class="box-header h">IP allowlist</h2>
    <div class="pad stack-sm">
      <p class="small secondary">
        <template v-if="of === 'enterprise'">On, a request from outside these networks reaches nothing of any of the enterprise's organizations that the public can't, nor these settings.</template>
        <template v-else>On, a request from outside these networks reaches nothing of this organization's that the public can't.</template>
        That holds in the browser, with API tokens, and over git (HTTPS and SSH). Public repositories stay readable. Actions' jobs aren't held to it.
      </p>
      <p class="small">Your address is <span class="mono">{{ yourIP || "unknown" }}</span>.</p>
      <label class="check">
        <input v-model="enabled" type="checkbox" :disabled="!canWrite" />
        <strong>Only allow these networks</strong>
      </label>
      <table v-if="rows.length" class="entries">
        <thead>
          <tr>
            <th scope="col">Network</th>
            <th scope="col">Description</th>
            <th scope="col"><span class="sr-only">Remove</span></th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="(r, i) in rows" :key="i">
            <td>
              <input v-model="r.cidr" class="input mono" :aria-label="`Network ${i + 1}`" placeholder="203.0.113.0/24" maxlength="64" :disabled="!canWrite"
                :aria-invalid="!!r.cidr.trim() && !validCIDR(r.cidr.trim())" />
            </td>
            <td><input v-model="r.description" class="input" :aria-label="`Description ${i + 1}`" placeholder="Office" maxlength="255" :disabled="!canWrite" /></td>
            <td>
              <button v-if="canWrite" type="button" class="btn btn-small btn-octicon" :aria-label="`Remove network ${i + 1}`" @click="rows.splice(i, 1)">
                <Icon name="x" />
              </button>
            </td>
          </tr>
        </tbody>
      </table>
      <p v-else class="small secondary">No networks yet.</p>
      <p v-if="canWrite" class="actions">
        <button type="button" class="btn btn-small" :disabled="rows.length >= 500" @click="rows.push({ cidr: '', description: '' })">Add a network</button>
        <button v-if="yourIP && !holdsYou" type="button" class="btn btn-small" @click="addMine">Add my address</button>
      </p>
      <p v-if="bad.length" class="small text-danger" role="alert">
        Not a network or an address: <span class="mono">{{ bad.map((r) => r.cidr).join(", ") }}</span>.
      </p>
      <p v-else-if="enabled && !holdsYou" class="small text-danger" role="alert">
        <Icon name="alert" /> None of these holds your own address, so turning the list on would shut you out. Add it first.
      </p>
      <p v-if="failed" class="small text-danger" role="alert">{{ failed }}</p>
      <p v-if="saved && !dirty" class="small text-success" role="status"><Icon name="check" /> Saved.</p>
      <div v-if="canWrite" class="form-actions">
        <button type="submit" class="btn btn-primary" :disabled="busy || !dirty || bad.length > 0 || (enabled && !holdsYou)">Save</button>
        <button v-if="dirty" type="button" class="btn" @click="reset(list)">Discard changes</button>
      </div>
    </div>
  </form>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.pad {
  padding: var(--space-4);
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.stack-sm p {
  margin: 0;
}

.check {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.entries {
  width: 100%;
  border-collapse: collapse;
}

.entries th {
  text-align: left;
  font-weight: 600;
  font-size: var(--font-size-small);
  padding: 0 var(--space-2) var(--space-1) 0;
}

.entries td {
  padding: var(--space-1) var(--space-2) var(--space-1) 0;
}

.entries td:first-child {
  width: 40%;
}

.entries td:last-child {
  width: 1%;
}

.entries .input {
  width: 100%;
}

.actions {
  display: flex;
  gap: var(--space-2);
}
</style>
