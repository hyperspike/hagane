<script setup lang="ts">
// A repo's pull requests: open, merged or closed, with their branches,
// review state and labels. New pull request starts at the compare page.
import StatusIcon from "@/components/checks/StatusIcon.vue";
import { headLabel } from "@/lib/pulls";
import { computed } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import type { Pull } from "@/api/types";
import Avatar from "@/components/Avatar.vue";
import { foreign, from, nameOf } from "@/lib/byline";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LabelChip from "@/components/LabelChip.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import type { IconName } from "@/icons.gen";
import { compareLink, issuesLink, pullLink, pullsLink } from "@/lib/links";
import { call } from "@/lib/load";
import { usePaged } from "@/lib/paged";
import { useRepo } from "@/lib/repo";

type State = "open" | "merged" | "closed";
const route = useRoute();
const { ref: repoRef, repo } = useRepo();
const state = computed((): State => (route.query.state === "merged" || route.query.state === "closed" ? route.query.state : "open"));
const author = computed(() => (typeof route.query.author === "string" ? route.query.author : ""));
const pulls = usePaged(
  () => JSON.stringify([repoRef.value, state.value, author.value]),
  (cursor) =>
    call(
      api.GET("/repos/{owner}/{repo}/pulls", {
        params: { path: repoRef.value, query: { state: state.value, limit: 25, ...(author.value ? { author: author.value } : {}), ...(cursor ? { cursor } : {}) } },
      }),
    ),
);
const canCreate = computed(() => !repo.data?.archived && !!repo.data?.viewer_permissions?.includes("repo.pulls.create"));
const tabs: { state: State; icon: IconName; label: string }[] = [
  { state: "open", icon: "git-pull-request", label: "Open" },
  { state: "merged", icon: "git-merge", label: "Merged" },
  { state: "closed", icon: "git-pull-request-closed", label: "Closed" },
];
function icon(p: Pull): { name: IconName; cls: string; label: string } {
  if (p.merged) return { name: "git-merge", cls: "merged", label: "Merged" };
  if (p.issue.state === "closed") return { name: "git-pull-request-closed", cls: "text-danger", label: "Closed" };
  return p.draft ? { name: "git-pull-request", cls: "muted", label: "Draft" } : { name: "git-pull-request", cls: "text-success", label: "Open" };
}
const decision: Record<string, string> = { approved: "Approved", changes_requested: "Changes requested" };
</script>

<template>
  <div class="container page stack">
    <div class="toolbar">
      <p v-if="author" class="small">
        By {{ author }} · <RouterLink :to="pullsLink(repoRef, state === 'open' ? {} : { state })">Clear</RouterLink>
      </p>
      <span class="spacer" />
      <RouterLink v-if="canCreate" :to="compareLink(repoRef, repo.data?.default_branch ?? 'main', repo.data?.default_branch ?? 'main')" class="btn btn-primary">
        New pull request
      </RouterLink>
    </div>
    <section class="box" aria-label="Pull requests">
      <header class="box-header">
        <nav class="states" aria-label="State">
          <RouterLink
            v-for="tb in tabs"
            :key="tb.state"
            :to="pullsLink(repoRef, { ...(tb.state === 'open' ? {} : { state: tb.state }), ...(author ? { author } : {}) })"
            :class="{ on: state === tb.state }"
            :aria-current="state === tb.state ? 'page' : undefined"
          >
            <Icon :name="tb.icon" />{{ tb.label }}
          </RouterLink>
        </nav>
      </header>
      <ErrorState v-if="pulls.error" :error="pulls.error" />
      <Loading v-else-if="pulls.loading" />
      <p v-else-if="!pulls.items.length" class="box-empty">No {{ state }} pull requests.</p>
      <ul v-else class="list">
        <li v-for="p in pulls.items" :key="p.number" class="box-row pull">
          <Icon :name="icon(p).name" :class="icon(p).cls" :label="icon(p).label" />
          <div class="main">
            <div class="title-line">
              <RouterLink :to="pullLink(repoRef, p.number)" class="title">{{ p.issue.title }}</RouterLink>
              <StatusIcon v-if="p.head.sha && p.issue.state === 'open'" :repo="repoRef" :sha="p.head.sha" />
              <span v-if="p.draft && !p.merged && p.issue.state === 'open'" class="tag tag-outline">Draft</span>
              <span v-if="p.merge_queue_entry" class="tag tag-outline"><Icon name="git-merge-queue" :size="12" />Queued</span>
              <LabelChip v-for="l in p.issue.labels" :key="l.id" :name="l.name" :color="l.color" :to="issuesLink(repoRef, { labels: l.name })" />
            </div>
            <p class="muted small">
              #{{ p.number }}
              <template v-if="p.merged && p.merged_at">merged <RelTime :at="p.merged_at" /></template>
              <template v-else-if="p.issue.state === 'closed' && p.issue.closed_at">closed <RelTime :at="p.issue.closed_at" /></template>
              <template v-else>opened <RelTime :at="p.issue.created_at" /></template>
              by <template v-if="foreign(p.issue.author)">{{ nameOf(p.issue.author) }} ({{ from(p.issue.author) }})</template><RouterLink v-else :to="pullsLink(repoRef, { ...(state === 'open' ? {} : { state }), author: p.issue.author.login })" class="link-plain">{{ p.issue.author.login }}</RouterLink>
              · <span class="mono">{{ headLabel(p) }}</span> → <span class="mono">{{ p.base.ref }}</span>
              <template v-if="decision[p.review_decision] && !p.merged"> · <span :class="p.review_decision === 'approved' ? 'text-success' : 'text-danger'">{{ decision[p.review_decision] }}</span></template>
            </p>
          </div>
          <div class="meta">
            <span class="assignees">
              <Avatar v-for="a in p.issue.assignees" :key="a.login" :name="a.login" :src="a.avatar_url" :size="20" :title="`Assigned to ${a.login}`" />
            </span>
            <RouterLink v-if="p.issue.comments" :to="pullLink(repoRef, p.number)" class="comments muted" :aria-label="`${p.issue.comments} comments`"><Icon name="comment" />{{ p.issue.comments }}</RouterLink>
          </div>
        </li>
      </ul>
      <LoadMore v-if="pulls.next" :loading="pulls.loadingMore" @more="pulls.more" />
    </section>
  </div>
</template>

<style scoped>
.toolbar {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.spacer {
  flex: 1;
}

.states {
  display: flex;
  gap: var(--space-4);
}

.states a {
  display: inline-flex;
  align-items: center;
  gap: var(--space-1);
  color: var(--color-text-secondary);
  text-decoration: none;
}

.states a.on {
  color: var(--color-text-strong);
  font-weight: var(--font-weight-semibold);
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.pull {
  align-items: flex-start;
}

.pull > :first-child {
  margin-top: 3px;
}

.main {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.title-line {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-1) var(--space-2);
}

.title {
  font-weight: var(--font-weight-semibold);
  color: var(--color-text-strong);
}

.merged {
  color: var(--color-text-link);
}

.mono {
  font-family: var(--font-mono);
  font-size: var(--font-size-xs);
}

.meta {
  display: flex;
  align-items: center;
  gap: var(--space-3);
}

.assignees {
  display: flex;
  gap: 2px;
}

.comments {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  text-decoration: none;
}
</style>
