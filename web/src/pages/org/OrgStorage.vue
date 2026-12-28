<script setup lang="ts">
// Org settings › Storage: what the org stores, by kind, against its limit
// (getOrgStorage). The enterprise's owners set limits; nothing here does.
import { computed } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { bytes } from "@/lib/format";
import { call, useLoad } from "@/lib/load";
import { useOrg } from "@/lib/org";
import { CATEGORY_LABEL, LIMIT_FROM, storageShare } from "@/lib/storage";

const { login } = useOrg();
const st = useLoad(login, () => call(api.GET("/orgs/{org}/storage", { params: { path: { org: login.value } } })));
const share = computed(() => (st.data ? storageShare(st.data.used, st.data.quota) : 0));
const rows = computed(() => [...(st.data?.categories ?? [])].sort((a, b) => b.bytes - a.bytes));
</script>

<template>
  <div class="stack">
    <ErrorState v-if="st.error" :error="st.error" />
    <Loading v-else-if="!st.data" />
    <section v-else class="box" aria-labelledby="ost-h">
      <h2 id="ost-h" class="box-header h">Storage</h2>
      <div class="box-body stack">
        <p>
          <strong>{{ bytes(st.data.used) }}</strong>
          <template v-if="st.data.quota > 0"> of {{ bytes(st.data.quota) }} ({{ LIMIT_FROM[st.data.quota_from] }})</template>
          <template v-else>, with no limit</template>
        </p>
        <div v-if="st.data.quota > 0" class="meter" role="meter" :aria-valuenow="share" aria-valuemin="0" aria-valuemax="100" aria-label="Storage used">
          <span :class="['fill', st.data.level]" :style="{ width: `${Math.min(share, 100)}%` }" />
        </div>
        <p v-if="st.data.level === 'full'" class="text-danger" role="alert">
          {{ login }} is at its limit: pushes and uploads are refused. Reading and deleting still work; delete something, or ask an enterprise owner for more.
        </p>
        <p v-else-if="st.data.level === 'warning'" class="text-attention" role="status">{{ login }} is past {{ bytes(st.data.warn_at) }}, near its limit.</p>
        <table class="table">
          <thead>
            <tr><th scope="col">What</th><th scope="col" class="num">Bytes</th></tr>
          </thead>
          <tbody>
            <tr v-for="c in rows" :key="c.category">
              <td>{{ CATEGORY_LABEL[c.category] }}</td>
              <td class="num">{{ bytes(c.bytes) }}</td>
            </tr>
          </tbody>
        </table>
        <p class="small secondary">
          The total follows every upload and deletion, and is checked against what's stored every few minutes<template v-if="st.data.reconciled_at">,
            last <RelTime :at="st.data.reconciled_at" /></template>. Git data counts once the git servers report it. Each repository's own limits (LFS, packages,
          releases, attachments, Actions) still apply inside the organization's.
        </p>
      </div>
    </section>
  </div>
</template>

<style scoped>
.meter {
  height: 8px;
  border-radius: 4px;
  background: var(--color-surface-inset);
  overflow: hidden;
}

.fill {
  display: block;
  height: 100%;
  background: var(--color-success-text);
}

.fill.warning {
  background: var(--color-attention-text);
}

.fill.full {
  background: var(--color-danger-text);
}

.table {
  width: 100%;
  border-collapse: collapse;
}

.table th,
.table td {
  padding: var(--space-1) var(--space-2);
  border-top: var(--border-width) solid var(--color-border-subtle);
  text-align: left;
}

.table .num {
  text-align: right;
  font-variant-numeric: tabular-nums;
}
</style>
