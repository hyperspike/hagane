<script setup lang="ts">
// The latest-commit strip on top of a file table or file view.
import StatusIcon from "./checks/StatusIcon.vue";
import VerifiedBadge from "@/components/VerifiedBadge.vue";
import type { GitCommit } from "@/api/types";
import type { RouteLocationRaw } from "vue-router";
import type { RepoRef } from "@/lib/links";
import { commitLink } from "@/lib/links";
import { shortSha } from "@/lib/format";
import Avatar from "./Avatar.vue";
import Icon from "./Icon.vue";
import RelTime from "./RelTime.vue";

defineProps<{ repo: RepoRef; commit: GitCommit; history?: RouteLocationRaw }>();
</script>

<template>
  <div class="commit-bar">
    <Avatar :name="commit.author.name" :size="24" />
    <span class="author strong">{{ commit.author.name }}</span>
    <RouterLink :to="commitLink(repo, commit.id)" class="sha">{{ shortSha(commit.id) }}</RouterLink>
    <RouterLink :to="commitLink(repo, commit.id)" class="subject link-plain ellipsis">{{ commit.subject }}</RouterLink>
    <VerifiedBadge :v="commit.verification" />
    <StatusIcon :repo="repo" :sha="commit.id" />
    <span class="spacer" />
    <RelTime :at="commit.committer.date" class="muted when" />
    <RouterLink v-if="history" :to="history" class="btn btn-small history"><Icon name="history" />History</RouterLink>
  </div>
</template>

<style scoped>
.commit-bar {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  min-height: 40px;
  padding: 6px 10px;
  background: var(--color-surface-box-header);
  border-radius: var(--radius-default) var(--radius-default) 0 0;
}

.author {
  white-space: nowrap;
}

.when {
  white-space: nowrap;
}

@media (max-width: 767.98px) {
  .sha,
  .when {
    display: none;
  }
}
</style>
