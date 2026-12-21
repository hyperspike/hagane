<script setup lang="ts">
// A revision's history, optionally of one path: commits by day, newest
// first, each with its id and a link to the tree at that commit.
import StatusIcon from "@/components/checks/StatusIcon.vue";
import VerifiedBadge from "@/components/VerifiedBadge.vue";
import { computed } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import Avatar from "@/components/Avatar.vue";
import Breadcrumb from "@/components/Breadcrumb.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RefSelector from "@/components/RefSelector.vue";
import RelTime from "@/components/RelTime.vue";
import { dayLabel, groupBy, shortSha } from "@/lib/format";
import { commitLink, historyLink, param, treeLink } from "@/lib/links";
import { call } from "@/lib/load";
import { usePaged } from "@/lib/paged";
import { useRepo } from "@/lib/repo";

const route = useRoute();
const { ref: repoRef, repo } = useRepo();
const gitRef = computed(() => param(route.params.ref) || repo.data!.default_branch);
const path = computed(() => param(route.params.path));

const commits = usePaged(
  () => [repoRef.value, gitRef.value, path.value],
  (cursor) =>
    call(
      api.GET("/repos/{owner}/{repo}/commits", {
        params: {
          path: repoRef.value,
          query: { ref: gitRef.value, limit: 50, ...(path.value ? { path: path.value } : {}), ...(cursor ? { cursor } : {}) },
        },
      }),
    ),
);
const days = computed(() => groupBy(commits.items, (c) => dayLabel(c.committer.date)));
</script>

<template>
  <div class="container page stack">
    <div class="toolbar">
      <RefSelector :repo="repoRef" :current="gitRef" :default-branch="repo.data?.default_branch" :to="(r) => historyLink(repoRef, r, path)" />
      <Breadcrumb v-if="path" :repo="repoRef" :git-ref="gitRef" :path="path" />
    </div>
    <h1 class="title">
      History<template v-if="path"> for <span class="mono">{{ path }}</span></template>
    </h1>

    <ErrorState v-if="commits.error && !commits.items.length" :error="commits.error" />
    <Loading v-else-if="commits.loading" />
    <div v-else-if="!commits.items.length" class="box box-empty">No commits change this path.</div>
    <template v-else>
      <section v-for="d in days" :key="d.key + d.items[0]!.id" class="day" :aria-label="`Commits on ${d.key}`">
        <h2 class="day-h"><Icon name="git-commit" class="secondary" />Commits on {{ d.key }}</h2>
        <ol class="box list">
          <li v-for="c in d.items" :key="c.id" class="box-row commit">
            <div class="main">
              <div class="title">
                <RouterLink :to="commitLink(repoRef, c.id)" class="subject link-plain strong">{{ c.subject }}</RouterLink>
                <VerifiedBadge :v="c.verification" />
                <StatusIcon :repo="repoRef" :sha="c.id" />
              </div>
              <div class="meta muted">
                <Avatar :name="c.author.name" :size="20" />
                <span class="strong author">{{ c.author.name }}</span>
                {{ c.author.name === c.committer.name ? "committed" : "authored" }}
                <RelTime :at="c.committer.date" />
              </div>
            </div>
            <div class="btn-group">
              <RouterLink :to="commitLink(repoRef, c.id)" class="btn btn-small mono" :aria-label="`Commit ${c.id}`">{{ shortSha(c.id) }}</RouterLink>
              <RouterLink :to="treeLink(repoRef, c.id, path)" class="btn btn-small" :aria-label="`Browse the files at ${shortSha(c.id)}`" title="Browse the files at this commit">
                <Icon name="code" />
              </RouterLink>
            </div>
          </li>
        </ol>
      </section>
      <ErrorState v-if="commits.error" :error="commits.error" />
      <LoadMore v-if="commits.next" :loading="commits.loadingMore" label="Older" @more="commits.more" />
    </template>
  </div>
</template>

<style scoped>
.title {
  font-size: var(--font-size-h3);
  font-weight: var(--font-weight-regular);
  margin: 0;
  overflow-wrap: anywhere;
}

.day {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.day-h {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  margin: 0;
  font-size: var(--font-size-base);
  font-weight: var(--font-weight-regular);
  color: var(--color-text-muted);
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.commit {
  align-items: flex-start;
}

.main {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
}

.title {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

.subject {
  overflow-wrap: anywhere;
}

.meta {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  font-size: var(--font-size-ui-sm);
}

.author {
  color: var(--color-text-default);
}
</style>
