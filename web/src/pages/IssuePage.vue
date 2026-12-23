<script setup lang="ts">
// One issue: the header, then the conversation (lib/thread.ts and
// Conversation.vue, which pull requests share).
import { computed, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import Byline from "@/components/Byline.vue";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import ClosingLinks from "@/components/issues/ClosingLinks.vue";
import Conversation from "@/components/issues/Conversation.vue";
import IssueHeader from "@/components/issues/IssueHeader.vue";
import SimilarIssues from "@/components/issues/SimilarIssues.vue";
import StateBadge from "@/components/issues/StateBadge.vue";
import { issuesLink, param, pullLink } from "@/lib/links";
import { useRepo } from "@/lib/repo";
import { useThread } from "@/lib/thread";

const route = useRoute();
const router = useRouter();
const { ref: repoRef, repo } = useRepo();
const number = computed(() => Number(param(route.params.number)));
const t = useThread(repoRef, number, () => !!repo.data?.archived);
const i = computed(() => t.issue.data);
// A pull request's number answers here too; its page is the pull request's.
watch(i, (v) => v?.pull_request && router.replace(pullLink(repoRef.value, v.number)));
</script>

<template>
  <div class="container page">
    <ErrorState v-if="t.issue.error" :error="t.issue.error" />
    <Loading v-else-if="!i" />
    <template v-else>
      <IssueHeader :t="t" class="rule">
        <template #badge><StateBadge :state="i.state" :reason="i.state_reason" /></template>
        <template #sub>
          <span class="secondary">
            <Byline :who="i.author" /> opened this <RelTime :at="i.created_at" /> · {{ i.comments }} comment{{ i.comments === 1 ? "" : "s" }}
          </span>
        </template>
      </IssueHeader>
      <Conversation :t="t" :repo="repoRef" @deleted="router.push(issuesLink(repoRef))">
        <template v-if="!i.pull_request" #sidebar-top><ClosingLinks :repo="repoRef" :items="i.closing_pulls" pulls /></template>
        <template v-if="!i.pull_request" #sidebar-bottom><SimilarIssues :repo="repoRef" :number="i.number" /></template>
      </Conversation>
    </template>
  </div>
</template>

<style scoped>
.rule {
  padding-bottom: var(--space-4);
  border-bottom: var(--border-width) solid var(--color-border-default);
}
</style>
