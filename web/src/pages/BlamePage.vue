<script setup lang="ts">
// Each run of lines beside the commit that last changed it.
import { computed } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import type { GitCommit } from "@/api/types";
import Avatar from "@/components/Avatar.vue";
import Breadcrumb from "@/components/Breadcrumb.vue";
import CodeRuns from "@/components/CodeRuns.vue";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { blobLink, commitLink, param } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { useRepo } from "@/lib/repo";

const route = useRoute();
const { ref: repoRef } = useRepo();
const gitRef = computed(() => param(route.params.ref));
const path = computed(() => param(route.params.path));

const blame = useLoad(
  () => [repoRef.value, gitRef.value, path.value],
  () => call(api.GET("/repos/{owner}/{repo}/blame", { params: { path: repoRef.value, query: { ref: gitRef.value, path: path.value, highlight: true } } })),
);
const commits = computed(() => new Map<string, GitCommit>((blame.data?.commits ?? []).map((c) => [c.id, c])));
</script>

<template>
  <div class="container page stack">
    <div class="toolbar">
      <Breadcrumb :repo="repoRef" :git-ref="gitRef" :path="path" />
      <span class="spacer" />
      <RouterLink :to="blobLink(repoRef, gitRef, path)" class="btn btn-small">View file</RouterLink>
    </div>
    <ErrorState v-if="blame.error" :error="blame.error" />
    <Loading v-else-if="!blame.data" />
    <section v-else class="box" :aria-label="`Blame of ${path}`">
      <div class="code-scroll">
        <table class="code-table blame">
          <tbody>
            <template v-for="r in blame.data.ranges" :key="r.first_line">
              <tr v-for="(line, i) in r.lines" :key="r.first_line + i" :class="{ first: i === 0 }">
                <td v-if="i === 0" class="who" :rowspan="r.lines.length">
                  <div v-if="commits.get(r.commit_id)" class="who-inner">
                    <Avatar :name="commits.get(r.commit_id)!.author.name" :size="18" />
                    <RouterLink :to="commitLink(repoRef, r.commit_id)" class="link-plain ellipsis subject">{{ commits.get(r.commit_id)!.subject }}</RouterLink>
                    <RelTime :at="commits.get(r.commit_id)!.committer.date" class="muted when" />
                  </div>
                </td>
                <td class="code-num">{{ r.first_line + i }}</td>
                <td class="code-line"><CodeRuns :text="line" :runs="r.highlight?.length === r.lines.length ? r.highlight[i] : undefined" /></td>
              </tr>
            </template>
          </tbody>
        </table>
      </div>
      <p v-if="blame.data.truncated" class="box-empty small">Only the first part of this file is shown.</p>
    </section>
  </div>
</template>

<style scoped>
.code-scroll {
  overflow-x: auto;
}

.blame tr.first td {
  border-top: var(--border-width) solid var(--color-border-default);
}

.blame tr.first:first-child td {
  border-top: 0;
}

.who {
  width: 340px;
  max-width: 340px;
  padding: 0 10px !important;
  font-family: var(--font-sans);
  font-size: var(--font-size-sm);
  border-right: var(--border-width) solid var(--color-border-default);
  background: var(--color-surface-page);
}

.who-inner {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  height: var(--line-height-code);
}

.subject {
  flex: 1;
}

.when {
  white-space: nowrap;
}

@media (max-width: 767.98px) {
  .who {
    width: 160px;
    max-width: 160px;
  }

  .when {
    display: none;
  }
}
</style>
