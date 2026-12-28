<script setup lang="ts">
// A repo's settings › Reported content (docs/design/impersonation-and-abuse.md):
// the maintainers' queue. Abuse and off-topic posts on its issues and pull
// requests come here; resolve may hide the comment, lock the thread or
// block the author from the org, and what needs more goes to the admins.
import { computed, reactive, ref } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import LoadMore from "@/components/LoadMore.vue";
import AbuseReportItem from "@/components/moderation/AbuseReportItem.vue";
import { call } from "@/lib/load";
import { reportsChanged, type AbuseAction, type AbuseReport } from "@/lib/moderation";
import { failure } from "@/lib/mutate";
import { usePaged } from "@/lib/paged";
import { useRepo } from "@/lib/repo";

type StateFilter = "open" | "resolved" | "dismissed" | "all";
const { ref: repoRef } = useRepo();
const path = computed(() => ({ owner: repoRef.value.owner, repo: repoRef.value.repo }));
const state = ref<StateFilter>("open");
const list = usePaged(
  () => `${path.value.owner}/${path.value.repo}#${state.value}#${reportsChanged.value}`,
  (cursor) => call(api.GET("/repos/{owner}/{repo}/abuse-reports", { params: { path: path.value, query: { state: state.value, limit: 50, ...(cursor ? { cursor } : {}) } } })),
);
const busy = ref("");
const errors = reactive<Record<string, string>>({});
async function run(r: AbuseReport, f: () => Promise<unknown>) {
  busy.value = r.id;
  errors[r.id] = "";
  try {
    await f();
    reportsChanged.value++;
  } catch (e) {
    errors[r.id] = failure(e);
  } finally {
    busy.value = "";
  }
}
const decide = (r: AbuseReport, body: { state: "resolved" | "dismissed"; action: AbuseAction; note: string }) =>
  run(r, () => call(api.POST("/repos/{owner}/{repo}/abuse-reports/{report_id}/decision", { params: { path: { ...path.value, report_id: r.id } }, body })));
const escalate = (r: AbuseReport) => run(r, () => call(api.POST("/repos/{owner}/{repo}/abuse-reports/{report_id}/escalate", { params: { path: { ...path.value, report_id: r.id } } })));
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
      <h2 class="h">Reported content</h2>
      <p class="secondary small intro">
        Posts people reported here as abusive or off-topic. Resolve one, and hide the comment, lock the conversation, or block its author from the organization; dismiss
        it if there's nothing wrong; or hand it to the enterprise's admins. Spam, malware and the like go to the admins directly.
      </p>
    </div>
    <section class="box" aria-labelledby="rr-h">
      <div class="box-header"><h3 id="rr-h" class="hh">Reports</h3></div>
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
          as="maintainer"
          :busy="busy === r.id"
          :error="errors[r.id]"
          @decide="(b) => decide(r, b)"
          @escalate="escalate(r)"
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
</style>
