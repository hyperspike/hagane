<script setup lang="ts">
// Enterprise settings › Abuse reports (docs/design/impersonation-and-abuse.md):
// the admins' queue. Spam, malware, sensitive data and the like come here,
// and so does whatever a repository's maintainers hand on; abuse and
// off-topic posts go to the maintainers first. Resolve may act: hide the
// comment, lock the thread, block the author from the org, or suspend them.
import { computed, reactive, ref } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import LoadMore from "@/components/LoadMore.vue";
import AbuseReportItem from "@/components/moderation/AbuseReportItem.vue";
import { useEnterprise } from "@/lib/enterprise";
import { call } from "@/lib/load";
import { reportsChanged, type AbuseAction, type AbuseReport } from "@/lib/moderation";
import { failure } from "@/lib/mutate";
import { usePaged } from "@/lib/paged";

type StateFilter = "open" | "resolved" | "dismissed" | "all";
const { slug, can } = useEnterprise();
const path = computed(() => ({ enterprise: slug.value }));
const state = ref<StateFilter>("open");
const route = ref<"" | "maintainers" | "admins">("admins");
const list = usePaged(
  () => `${slug.value}#${state.value}#${route.value}#${reportsChanged.value}`,
  (cursor) =>
    call(
      api.GET("/enterprises/{enterprise}/abuse-reports", {
        params: { path: path.value, query: { state: state.value, limit: 50, ...(route.value ? { route: route.value } : {}), ...(cursor ? { cursor } : {}) } },
      }),
    ),
);
const busy = ref("");
const errors = reactive<Record<string, string>>({});
async function decide(r: AbuseReport, body: { state: "resolved" | "dismissed"; action: AbuseAction; note: string }) {
  busy.value = r.id;
  errors[r.id] = "";
  try {
    await call(api.POST("/enterprises/{enterprise}/abuse-reports/{report_id}/decision", { params: { path: { ...path.value, report_id: r.id } }, body }));
    reportsChanged.value++;
  } catch (e) {
    errors[r.id] = failure(e);
  } finally {
    busy.value = "";
  }
}
const STATES: { value: StateFilter; label: string }[] = [
  { value: "open", label: "Open" },
  { value: "resolved", label: "Resolved" },
  { value: "dismissed", label: "Dismissed" },
  { value: "all", label: "All" },
];
</script>

<template>
  <div class="stack">
    <div>
      <h2 class="h">Abuse reports</h2>
      <p class="secondary small intro">
        What people reported. Spam, malware, sensitive data, copyright and reports about people or repositories come to you; abuse and off-topic posts go to the
        repository's maintainers, who can hand them on. Every decision is audited. The reporter sees only that it was decided.
      </p>
    </div>
    <section class="box" aria-labelledby="ab-h">
      <div class="box-header bar">
        <h3 id="ab-h" class="hh">Reports</h3>
        <span class="spacer" />
        <label for="ab-route" class="sr-only">Whose</label>
        <select id="ab-route" v-model="route" class="input input-small">
          <option value="admins">For the admins</option>
          <option value="maintainers">With maintainers</option>
          <option value="">Everyone's</option>
        </select>
      </div>
      <nav class="tabs inset" aria-label="Report state">
        <button v-for="s in STATES" :key="s.value" type="button" class="tab" :class="{ active: state === s.value }" :aria-pressed="state === s.value" @click="state = s.value">
          {{ s.label }}
        </button>
      </nav>
      <ErrorState v-if="list.error" :error="list.error" />
      <Loading v-else-if="list.loading" />
      <p v-else-if="!list.items.length" class="box-empty">{{ state === "open" ? "Nothing to triage." : "No reports." }}</p>
      <ul v-else class="list">
        <AbuseReportItem
          v-for="r in list.items"
          :key="r.id"
          :report="r"
          :as="can('enterprise.abuse.write') ? 'admin' : 'viewer'"
          :busy="busy === r.id"
          :error="errors[r.id]"
          @decide="(b) => decide(r, b)"
        />
      </ul>
      <LoadMore v-if="list.next" :loading="list.loadingMore" @more="list.more" />
    </section>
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

.bar {
  display: flex;
  align-items: center;
}
</style>
