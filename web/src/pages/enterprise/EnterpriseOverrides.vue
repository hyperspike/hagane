<script setup lang="ts">
// Enterprise settings › Emergency overrides: who bypassed which
// repository's rules, when, for how long and why, newest first; those who
// may can end an active one here. They're started from a blocked pull
// request (the merge box) or through the API.
import { computed, ref } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { useEnterprise } from "@/lib/enterprise";
import { issueLink } from "@/lib/links";
import { splitName } from "@/lib/refs";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { overridesChanged, timeLeft, type Override } from "@/lib/overrides";

const { slug, can } = useEnterprise();
const path = computed(() => ({ enterprise: slug.value }));
const active = ref(true);
const more = ref<Override[]>([]);
const next = ref<string | undefined>();
const list = useLoad(
  () => `${slug.value}#${active.value}#${overridesChanged.value}`,
  async () => {
    more.value = [];
    const p = await call(api.GET("/enterprises/{enterprise}/overrides", { params: { path: path.value, query: { active: active.value, limit: 50 } } }));
    next.value = p.next_cursor ?? undefined;
    return p.items;
  },
);
const items = computed(() => [...(list.data ?? []), ...more.value]);
const loadingMore = ref(false);
async function loadMore() {
  if (!next.value) return;
  loadingMore.value = true;
  try {
    const p = await call(api.GET("/enterprises/{enterprise}/overrides", { params: { path: path.value, query: { active: active.value, limit: 50, cursor: next.value } } }));
    more.value.push(...p.items);
    next.value = p.next_cursor ?? undefined;
  } finally {
    loadingMore.value = false;
  }
}
const error = ref("");
async function end(o: Override) {
  if (!confirm(`End ${o.holder}'s emergency override on ${o.repo}? The rules apply to them again at once.`)) return;
  error.value = "";
  try {
    await call(api.POST("/enterprises/{enterprise}/overrides/{override_id}/end", { params: { path: { ...path.value, override_id: o.id } } }));
    overridesChanged.value++;
  } catch (e) {
    error.value = failure(e);
  }
}
</script>

<template>
  <div class="stack">
    <div>
      <h2 class="h">Emergency overrides</h2>
      <p class="secondary small intro">
        For up to four hours, someone with the permission stops a repository's rules applying to them, for a reason given on an issue or pull request.
        Each is audited, goes on that thread's timeline, and the organization's owners are told. Start one from a blocked pull request.
      </p>
    </div>
    <section class="box" aria-labelledby="eo-h">
      <div class="box-header bar"><h3 id="eo-h" class="hh">Overrides</h3></div>
      <nav class="tabs inset" aria-label="Overrides">
        <button type="button" class="tab" :class="{ active }" :aria-pressed="active" @click="active = true">Active</button>
        <button type="button" class="tab" :class="{ active: !active }" :aria-pressed="!active" @click="active = false">All</button>
      </nav>
      <p v-if="error" class="pad text-danger" role="alert">{{ error }}</p>
      <ErrorState v-if="list.error" :error="list.error" />
      <Loading v-else-if="!list.data" />
      <p v-else-if="!items.length" class="box-empty">{{ active ? "No override is active." : "No overrides yet." }}</p>
      <ul v-else class="list">
        <li v-for="o in items" :key="o.id" class="row override">
          <Icon name="shield" :class="o.active ? 'text-attention' : 'muted'" />
          <div class="grow">
            <p>
              <strong>{{ o.holder }}</strong> on
              <RouterLink :to="issueLink(splitName(o.repo), o.issue_number)" class="mono">{{ o.repo }}#{{ o.issue_number }}</RouterLink>
              <span v-if="o.active" class="tag tag-outline">{{ timeLeft(o.ends_at) }}</span>
            </p>
            <p class="small reason">{{ o.reason }}</p>
            <p class="small secondary">
              Started <RelTime :at="o.started_at" />;
              <template v-if="o.ended_at">ended by {{ o.ended_by }} <RelTime :at="o.ended_at" /></template>
              <template v-else-if="o.active">ends <RelTime :at="o.ends_at" /></template>
              <template v-else>ended on its own <RelTime :at="o.ends_at" /></template>.
            </p>
          </div>
          <button v-if="o.active && can('enterprise.overrides.write')" type="button" class="btn btn-small" :aria-label="`End ${o.holder}'s override on ${o.repo}`" @click="end(o)">
            End it
          </button>
        </li>
      </ul>
      <LoadMore v-if="next" :loading="loadingMore" @more="loadMore" />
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

.override {
  align-items: flex-start;
}

.override p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}

.reason {
  white-space: pre-wrap;
  word-break: break-word;
}
</style>
