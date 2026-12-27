<script setup lang="ts">
// Contributor graphs (getContributorStats, D7): the default branch's
// commits of the last year by week, the repo's and each author's.
import { computed, ref } from "vue";
import { api } from "@/api/client";
import Avatar from "@/components/Avatar.vue";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import WeekBars from "@/components/WeekBars.vue";
import { call, useLoad } from "@/lib/load";
import { useRepo } from "@/lib/repo";

const { ref: repoRef } = useRepo();
const stats = useLoad(
  () => [repoRef.value.owner, repoRef.value.repo],
  () => call(api.GET("/repos/{owner}/{repo}/stats/contributors", { params: { path: repoRef.value } })),
);
const weeks = computed(() => stats.data?.weeks.map((w) => w.week) ?? []);
const counts = computed(() => stats.data?.weeks.map((w) => w.commits) ?? []);
const total = computed(() => counts.value.reduce((a, b) => a + b, 0));
// Authors share one scale, so their graphs compare.
const authorMax = computed(() => Math.max(1, ...(stats.data?.authors.flatMap((a) => a.weeks) ?? [1])));
const table = ref(false);
</script>

<template>
  <div class="container page stack">
    <ErrorState v-if="stats.error" :error="stats.error" />
    <Loading v-else-if="!stats.data" />
    <template v-else>
      <section class="box" aria-labelledby="commits-h">
        <header class="box-header">
          <h1 id="commits-h" class="h2">Commits</h1>
          <span class="secondary small">{{ total }} on the default branch in the last year, merges left out</span>
          <span class="spacer" />
          <button type="button" class="btn btn-small" :aria-pressed="table" @click="table = !table">{{ table ? "Graph" : "Table" }}</button>
        </header>
        <div class="box-row">
          <table v-if="table" class="table small">
            <thead><tr><th scope="col">Week of</th><th scope="col">Commits</th></tr></thead>
            <tbody>
              <tr v-for="w in stats.data.weeks" :key="w.week"><td>{{ w.week }}</td><td>{{ w.commits }}</td></tr>
            </tbody>
          </table>
          <WeekBars v-else :counts="counts" :weeks="weeks" :height="120" label="Commits by week over the last year" />
          <p v-if="!table" class="axis small muted"><span>{{ weeks[0] }}</span><span>{{ weeks[weeks.length - 1] }}</span></p>
          <p v-if="stats.data.truncated" class="small muted">Only the newest 20,000 commits are counted; the oldest weeks show fewer than they had.</p>
        </div>
      </section>
      <section class="box" aria-labelledby="authors-h">
        <header class="box-header">
          <h2 id="authors-h" class="h2">Contributors</h2>
        </header>
        <p v-if="!stats.data.authors.length" class="box-row muted">Nobody has committed to the default branch in the last year.</p>
        <ul v-else class="list authors">
          <li v-for="a in stats.data.authors" :key="(a.user?.login ?? '') + a.name" class="box-row author">
            <div class="who">
              <template v-if="a.user">
                <Avatar :name="a.user.login" :src="a.user.avatar_url" :size="20" />
                <RouterLink :to="`/${a.user.login}`" class="strong">{{ a.user.login }}</RouterLink>
              </template>
              <span v-else class="strong">{{ a.name }}</span>
              <span class="small secondary">{{ a.commits }} {{ a.commits === 1 ? "commit" : "commits" }}</span>
            </div>
            <WeekBars :counts="a.weeks" :weeks="weeks" :height="40" :max="authorMax" :label="`${a.user?.login ?? a.name}'s commits by week`" />
          </li>
        </ul>
      </section>
    </template>
  </div>
</template>

<style scoped>
.axis {
  display: flex;
  justify-content: space-between;
  margin: var(--space-1) 0 0;
}

.author {
  display: grid;
  grid-template-columns: minmax(10rem, 14rem) 1fr;
  gap: var(--space-4);
  align-items: end;
}

.who {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

@media (max-width: 767.98px) {
  .author {
    grid-template-columns: 1fr;
  }
}
</style>
