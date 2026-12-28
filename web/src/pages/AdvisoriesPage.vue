<script setup lang="ts">
// A repo's Security tab: its published advisories for everyone, and the
// reports and drafts the viewer is an insider of; reporting a
// vulnerability privately, when the repo takes reports; and, for those
// who manage its advisories, a new draft and the reporting setting.
import { computed, ref } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import LoadMore from "@/components/LoadMore.vue";
import RelTime from "@/components/RelTime.vue";
import { SEVERITIES, STATES, severityClass, type AdvisoryState } from "@/lib/advisories";
import { advisoryLink, newAdvisoryLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { usePaged } from "@/lib/paged";
import { useRepo } from "@/lib/repo";
import { session } from "@/lib/session";

const { ref: repoRef, repo } = useRepo();
const path = computed(() => repoRef.value);
const filter = ref<AdvisoryState | "">("");
const round = ref(0);
const list = usePaged(
  () => `${JSON.stringify(path.value)}#${filter.value}#${round.value}`,
  (cursor) =>
    call(
      api.GET("/repos/{owner}/{repo}/security-advisories", {
        params: { path: path.value, query: { limit: 30, ...(filter.value ? { state: filter.value } : {}), ...(cursor ? { cursor } : {}) } },
      }),
    ),
);
const reporting = useLoad(
  () => `${JSON.stringify(path.value)}#${round.value}`,
  () => call(api.GET("/repos/{owner}/{repo}/private-vulnerability-reporting", { params: { path: path.value } })),
);
const manager = computed(() => !!repo.data?.viewer_permissions?.includes("repo.advisories.write") && session.user?.kind !== "agent");
const canReport = computed(
  () => !!reporting.data?.enabled && !!session.user && session.user.kind !== "agent" && !!repo.data?.viewer_permissions?.includes("repo.contents.read") && !repo.data.archived,
);
const busy = ref(false);
const error = ref("");
async function setReporting(on: boolean) {
  busy.value = true;
  error.value = "";
  try {
    await call(on ? api.PUT("/repos/{owner}/{repo}/private-vulnerability-reporting", { params: { path: path.value } }) : api.DELETE("/repos/{owner}/{repo}/private-vulnerability-reporting", { params: { path: path.value } }));
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div class="container page stack">
    <div class="top">
      <h1 class="h1">Security advisories</h1>
      <div class="actions">
        <RouterLink v-if="canReport" :to="newAdvisoryLink(repoRef, true)" class="btn btn-small">
          <Icon name="shield" />Report a vulnerability
        </RouterLink>
        <RouterLink v-if="manager && !repo.data?.archived" :to="newAdvisoryLink(repoRef)" class="btn btn-primary btn-small"><Icon name="plus" />New draft advisory</RouterLink>
      </div>
    </div>
    <p v-if="error" class="text-danger" role="alert">{{ error }}</p>

    <section v-if="manager" class="box" aria-labelledby="pvr-h">
      <header class="box-header head">
        <h2 id="pvr-h" class="h">Private vulnerability reporting</h2>
        <button v-if="reporting.data" type="button" class="btn btn-small" :disabled="busy || repo.data?.archived" @click="setReporting(!reporting.data.enabled)">
          {{ reporting.data.enabled ? "Turn off" : "Turn on" }}
        </button>
      </header>
      <p class="pad small secondary">
        <template v-if="reporting.data?.enabled">On: anyone who can read the code may report a vulnerability privately. Only they and those who manage advisories see the report.</template>
        <template v-else>Off: nobody can report a vulnerability privately here. Reports already made stay.</template>
      </p>
    </section>

    <section class="box" aria-labelledby="adv-h">
      <header class="box-header head">
        <h2 id="adv-h" class="h">Advisories</h2>
        <div class="btn-group" role="group" aria-label="Show">
          <button type="button" class="btn btn-small" :aria-pressed="filter === ''" @click="filter = ''">All</button>
          <button v-for="(w, k) in STATES" :key="k" type="button" class="btn btn-small" :aria-pressed="filter === k" @click="filter = k">{{ w }}</button>
        </div>
      </header>
      <ErrorState v-if="list.error" :error="list.error" />
      <Loading v-else-if="list.loading" />
      <p v-else-if="!list.items.length" class="box-empty">No security advisories{{ filter ? ` ${STATES[filter].toLowerCase()}` : "" }}.</p>
      <ul v-else class="list">
        <li v-for="a in list.items" :key="a.ghsa_id" class="box-row row">
          <Icon name="shield" :class="severityClass(a.severity)" />
          <div class="grow">
            <p>
              <RouterLink :to="advisoryLink(repoRef, a.ghsa_id)" class="strong link-plain">{{ a.summary }}</RouterLink>
              <span class="tag tag-outline">{{ STATES[a.state] }}</span>
              <span v-if="a.severity" class="tag tag-outline" :class="severityClass(a.severity)">{{ SEVERITIES[a.severity] }}</span>
            </p>
            <p class="small secondary">
              <span class="mono">{{ a.ghsa_id }}</span>
              <template v-if="a.published_at"> · published <RelTime :at="a.published_at" /></template>
              <template v-else> · <template v-if="a.reported">reported</template><template v-else>drafted</template> <RelTime :at="a.created_at" /></template>
              <template v-if="a.author"> by {{ a.author.login }}</template>
            </p>
          </div>
        </li>
      </ul>
      <LoadMore v-if="list.next" :loading="list.loadingMore" @more="list.more" />
    </section>
  </div>
</template>

<style scoped>
.top,
.head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-3);
  flex-wrap: wrap;
}

.actions {
  display: flex;
  gap: var(--space-2);
}

.h1 {
  margin: 0;
  font-size: var(--font-size-h2);
}

.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.pad {
  margin: 0;
  padding: var(--space-4);
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.row {
  gap: var(--space-3);
  align-items: flex-start;
}

.row p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}
</style>
