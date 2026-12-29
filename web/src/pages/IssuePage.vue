<script setup lang="ts">
// One issue: the header, then the conversation (lib/thread.ts and
// Conversation.vue, which pull requests share). Its evidence is a section
// under the description, and #evidence-N opens one beside the page.
import { computed, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import Byline from "@/components/Byline.vue";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import ClosingLinks from "@/components/issues/ClosingLinks.vue";
import Conversation from "@/components/issues/Conversation.vue";
import IssueHeader from "@/components/issues/IssueHeader.vue";
import IssueProjects from "@/components/issues/IssueProjects.vue";
import IssueTime from "@/components/issues/IssueTime.vue";
import Relationships from "@/components/issues/Relationships.vue";
import SimilarIssues from "@/components/issues/SimilarIssues.vue";
import SubIssues from "@/components/issues/SubIssues.vue";
import EvidenceList from "@/components/evidence/EvidenceList.vue";
import EvidencePanel from "@/components/evidence/EvidencePanel.vue";
import { evidenceFromHash } from "@/lib/evidence";
import { useEvidence } from "@/lib/evidenceCalls";
import StateBadge from "@/components/issues/StateBadge.vue";
import { issueLink, issuesLink, param, pullLink } from "@/lib/links";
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
const evidence = useEvidence(t, false);
const opened = computed(() => evidenceFromHash(route.hash));
// After a write in the panel: the issue, its timeline and the list again.
const reread = () => t.act(async () => {});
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
      <p v-if="t.offer" class="offer small" role="status">
        Every sub-issue of
        <RouterLink :to="issueLink({ owner: t.offer.owner, repo: t.offer.repo }, t.offer.number)">{{ t.offer.owner }}/{{ t.offer.repo }}#{{ t.offer.number }}</RouterLink>
        is closed. It stays open until someone closes it.
      </p>
      <Conversation :t="t" :repo="repoRef" @deleted="router.push(issuesLink(repoRef))">
        <template v-if="!i.pull_request" #after-body>
          <EvidenceList :at="t.at" :pull="false" :list="evidence" :can-add="t.canComment" @changed="reread" />
          <SubIssues :t="t" :repo="repoRef" />
        </template>
        <template v-if="!i.pull_request" #sidebar-top>
          <ClosingLinks :repo="repoRef" :items="i.closing_pulls" pulls />
          <Relationships :t="t" :repo="repoRef" />
          <IssueProjects :t="t" :repo="repoRef" />
          <IssueTime :t="t" />
        </template>
        <template v-if="!i.pull_request" #sidebar-bottom><SimilarIssues :repo="repoRef" :number="i.number" /></template>
      </Conversation>
      <EvidencePanel v-if="opened" :key="opened" :at="t.at" :pull="false" :number="opened" @close="router.replace({ hash: '' })" @changed="reread" />
    </template>
  </div>
</template>

<style scoped>
.offer {
  margin: var(--space-3) 0 0;
  padding: var(--space-2) var(--space-3);
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
  background: var(--color-state-open-bg);
}

.rule {
  padding-bottom: var(--space-4);
  border-bottom: var(--border-width) solid var(--color-border-default);
}
</style>
