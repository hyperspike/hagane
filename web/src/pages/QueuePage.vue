<script setup lang="ts">
// A branch's merge queue: the pull requests waiting to merge into it, in
// order, the first ones being tested together.
import { computed } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import StatusIcon from "@/components/checks/StatusIcon.vue";
import { pullLink, pullsLink, queueLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { useRepo } from "@/lib/repo";

const route = useRoute();
const router = useRouter();
const { ref: repoRef, repo } = useRepo();
const branch = computed(() => (typeof route.query.branch === "string" && route.query.branch) || repo.data?.default_branch || "");
const queue = useLoad(
  () => `${repoRef.value.owner}/${repoRef.value.repo}@${branch.value}`,
  () => call(api.GET("/repos/{owner}/{repo}/merge-queue", { params: { path: repoRef.value, query: { branch: branch.value } } })),
);
const methodWords: Record<string, string> = { merge: "merge commit", squash: "squash", rebase: "rebase", fast_forward: "fast-forward" };
function pick(e: Event) {
  const v = (e.target as HTMLInputElement).value.trim();
  if (v) router.replace(queueLink(repoRef.value, v));
}
</script>

<template>
  <div class="container page stack">
    <p><RouterLink :to="pullsLink(repoRef)" class="small"><Icon name="arrow-left" :size="12" /> Pull requests</RouterLink></p>
    <section class="box" aria-labelledby="q-h">
      <header class="box-header head">
        <h1 id="q-h" class="h"><Icon name="git-merge-queue" />Merge queue for <span class="mono">{{ branch }}</span></h1>
        <label class="small">
          <span class="sr-only">Branch</span>
          <input :value="branch" class="input input-small mono" aria-label="Branch" spellcheck="false" @change="pick" />
        </label>
      </header>
      <ErrorState v-if="queue.error" :error="queue.error" />
      <Loading v-else-if="!queue.data" />
      <p v-else-if="!queue.data.entries.length" class="box-empty">Nothing is queued.</p>
      <ol v-else class="list">
        <li v-for="e in queue.data.entries" :key="e.id" class="box-row entry">
          <span class="pos strong" :aria-label="`Number ${e.position}`">{{ e.position }}</span>
          <div class="main">
            <p>
              <RouterLink :to="pullLink(repoRef, e.number)" class="strong">{{ e.title }}</RouterLink>
              {{ " " }}<span class="muted">#{{ e.number }}</span>
              <span v-if="e.state === 'batched'" class="tag tag-outline">Being tested</span>
            </p>
            <p class="small muted">
              {{ methodWords[e.method] ?? e.method }} · added by {{ e.enqueued_by.login }} <RelTime :at="e.enqueued_at" />
            </p>
          </div>
          <StatusIcon v-if="e.candidate_sha" :repo="repoRef" :sha="e.candidate_sha" />
        </li>
      </ol>
    </section>
  </div>
</template>

<style scoped>
.head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-3);
}

.h {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  margin: 0;
  font-size: var(--font-size-base);
}

.input-small {
  height: var(--control-height-small);
  padding: 0 8px;
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.entry {
  gap: var(--space-3);
}

.pos {
  width: 2ch;
  text-align: right;
}

.main {
  flex: 1;
  min-width: 0;
}

.main p {
  margin: 0;
}
</style>
