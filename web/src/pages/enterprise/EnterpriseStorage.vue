<script setup lang="ts">
// Enterprise settings › Storage: the default limit on what each org
// stores, when owners are warned, and each org's own limit
// (docs/design/org-quotas-and-health.md). The server's operator may set a
// default under all of them (HAGANE_ORG_STORAGE_QUOTA).
import { computed, ref, watch } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { useEnterprise } from "@/lib/enterprise";
import { bytes } from "@/lib/format";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { CATEGORY_LABEL, LIMIT_FROM, parseSize } from "@/lib/storage";

type Limit = components["schemas"]["OrgStorageLimit"];
const { slug, can } = useEnterprise();
const path = computed(() => ({ enterprise: slug.value }));
const writer = computed(() => can("enterprise.storage.write"));

const settings = useLoad(slug, () => call(api.GET("/enterprises/{enterprise}/storage", { params: { path: path.value } })));
const total = computed(() => (settings.data?.categories ?? []).reduce((n, c) => n + c.bytes, 0));
const quota = ref("");
const warn = ref(80);
watch(
  () => settings.data,
  (s) => {
    if (!s) return;
    quota.value = s.default_quota ? bytes(s.default_quota) : "";
    warn.value = s.warn_percent;
  },
  { immediate: true },
);
const form = ref({ busy: false, error: "", saved: false });
async function save() {
  const q = parseSize(quota.value);
  if (q === null) {
    form.value = { busy: false, error: "The limit isn't a size, such as 500 GiB.", saved: false };
    return;
  }
  form.value = { busy: true, error: "", saved: false };
  try {
    settings.data = await call(
      api.PUT("/enterprises/{enterprise}/storage", { params: { path: path.value }, body: { default_quota: q || null, warn_percent: warn.value } }),
    );
    form.value.saved = true;
    tick.value++;
  } catch (e) {
    form.value.error = failure(e);
  } finally {
    form.value.busy = false;
  }
}

// Each org's, largest first, a page at a time.
const after = ref<string | undefined>();
const tick = ref(0);
const orgs = useLoad(
  () => `${slug.value}/${after.value ?? ""}/${tick.value}`,
  () => call(api.GET("/enterprises/{enterprise}/storage/orgs", { params: { path: path.value, query: after.value ? { after: after.value, limit: 50 } : { limit: 50 } } })),
);
const editing = ref("");
const override = ref("");
const rowError = ref("");
function edit(o: Limit) {
  editing.value = o.org;
  override.value = o.override === undefined ? "" : o.override === 0 ? "0" : bytes(o.override);
  rowError.value = "";
}
function replace(o: Limit) {
  if (orgs.data) orgs.data.orgs = orgs.data.orgs.map((x) => (x.org === o.org ? o : x));
}
async function setOverride(org: string) {
  const q = parseSize(override.value);
  if (q === null) {
    rowError.value = "That isn't a size, such as 50 GiB; 0 is no limit.";
    return;
  }
  try {
    replace(await call(api.PUT("/enterprises/{enterprise}/storage/orgs/{org}", { params: { path: { ...path.value, org } }, body: { quota: q } })));
    editing.value = "";
  } catch (e) {
    rowError.value = failure(e);
  }
}
async function clearOverride(org: string) {
  try {
    replace(await call(api.DELETE("/enterprises/{enterprise}/storage/orgs/{org}", { params: { path: { ...path.value, org } } })));
    editing.value = "";
  } catch (e) {
    rowError.value = failure(e);
  }
}
</script>

<template>
  <div class="stack">
    <div>
      <h2 class="h">Storage</h2>
      <p class="secondary small intro">
        Everything an organization stores counts toward one limit: git data, LFS files, packages, Actions artifacts and caches, release files and attachments. At
        the limit, pushes and uploads are refused, and reading and deleting still work. The organization's owners are told when it passes the warning share, and
        again when it's full.
      </p>
    </div>
    <ErrorState v-if="settings.error" :error="settings.error" />
    <Loading v-else-if="!settings.data" />
    <template v-else>
      <section class="box" aria-labelledby="est-h">
        <h3 id="est-h" class="box-header hh">Default limit</h3>
        <form class="box-body stack" @submit.prevent="save">
          <div class="field">
            <label for="est-quota">Each organization may store</label>
            <input id="est-quota" v-model="quota" class="input" placeholder="No limit" :disabled="!writer" aria-describedby="est-quota-h" />
            <p id="est-quota-h" class="small secondary">
              A size such as 500 GiB, or empty for none.
              <template v-if="settings.data.instance_quota > 0">With none, the server's default applies: {{ bytes(settings.data.instance_quota) }}.</template>
            </p>
          </div>
          <div class="field">
            <label for="est-warn">Warn owners at (percent of the limit)</label>
            <input id="est-warn" v-model.number="warn" class="input narrow" type="number" min="1" max="99" :disabled="!writer" />
          </div>
          <div v-if="writer" class="form-actions">
            <button type="submit" class="btn btn-primary" :disabled="form.busy">{{ form.busy ? "Saving…" : "Save" }}</button>
            <span v-if="form.saved" class="text-success" role="status">Saved.</span>
            <span v-if="form.error" class="text-danger" role="alert">{{ form.error }}</span>
          </div>
        </form>
      </section>

      <section class="box" aria-labelledby="est-all">
        <h3 id="est-all" class="box-header hh">The enterprise's storage: {{ bytes(total) }}</h3>
        <table class="table">
          <tbody>
            <tr v-for="c in settings.data.categories" :key="c.category">
              <td>{{ CATEGORY_LABEL[c.category] }}</td>
              <td class="num">{{ bytes(c.bytes) }}</td>
            </tr>
          </tbody>
        </table>
      </section>

      <section class="box" aria-labelledby="est-orgs">
        <h3 id="est-orgs" class="box-header hh">Organizations</h3>
        <ErrorState v-if="orgs.error" :error="orgs.error" />
        <Loading v-else-if="!orgs.data" />
        <p v-else-if="!orgs.data.orgs.length" class="box-empty">No organizations.</p>
        <table v-else class="table">
          <thead>
            <tr><th scope="col">Organization</th><th scope="col" class="num">Stores</th><th scope="col">Limit</th><th scope="col">Checked</th><th scope="col" /></tr>
          </thead>
          <tbody>
            <tr v-for="o in orgs.data.orgs" :key="o.org">
              <td>
                {{ o.org }}
                <span v-if="o.level !== 'ok'" :class="o.level === 'full' ? 'text-danger' : 'text-attention'"> · {{ o.level === "full" ? "full" : "near its limit" }}</span>
              </td>
              <td class="num">{{ bytes(o.used) }}</td>
              <td>
                <form v-if="editing === o.org" class="inline" @submit.prevent="setOverride(o.org)">
                  <label class="sr-only" :for="`est-o-${o.org}`">{{ o.org }}'s own limit</label>
                  <input :id="`est-o-${o.org}`" v-model="override" class="input narrow" placeholder="0 for none" />
                  <button type="submit" class="btn btn-sm">Set</button>
                  <button v-if="o.override !== undefined" type="button" class="btn btn-sm" @click="clearOverride(o.org)">Use the default</button>
                  <button type="button" class="btn btn-sm btn-invisible" @click="editing = ''">Cancel</button>
                  <span v-if="rowError" class="text-danger small" role="alert">{{ rowError }}</span>
                </form>
                <template v-else>
                  {{ o.quota > 0 ? bytes(o.quota) : "None" }}
                  <span class="small secondary">({{ LIMIT_FROM[o.quota_from] }})</span>
                </template>
              </td>
              <td class="small secondary"><RelTime v-if="o.reconciled_at" :at="o.reconciled_at" /><template v-else>Not yet</template></td>
              <td><button v-if="writer && editing !== o.org" type="button" class="btn btn-sm" @click="edit(o)">Change</button></td>
            </tr>
          </tbody>
        </table>
        <div v-if="orgs.data?.next || after" class="box-body form-actions">
          <button v-if="after" type="button" class="btn btn-sm" @click="after = undefined">First page</button>
          <button v-if="orgs.data?.next" type="button" class="btn btn-sm" @click="after = orgs.data.next">Next</button>
        </div>
      </section>
    </template>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro {
  margin: var(--space-1) 0 0;
}

.hh {
  margin: 0;
  font-size: var(--font-size-base);
}

.narrow {
  max-width: 10rem;
}

.inline {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-1);
  align-items: center;
}

.table {
  width: 100%;
  border-collapse: collapse;
}

.table th,
.table td {
  padding: var(--space-1) var(--space-3);
  border-top: var(--border-width) solid var(--color-border-subtle);
  text-align: left;
}

.table .num {
  text-align: right;
  font-variant-numeric: tabular-nums;
}
</style>
