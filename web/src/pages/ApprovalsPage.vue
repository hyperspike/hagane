<script setup lang="ts">
// Approvals: what your agents ask to do that needs your yes first, and
// what you've decided. An agent sees the requests it made.
import { computed, ref } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import type { Approval } from "@/api/types";
import ApprovalCard from "@/components/approvals/ApprovalCard.vue";
import ErrorState from "@/components/ErrorState.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import { call } from "@/lib/load";
import { usePaged } from "@/lib/paged";
import { session } from "@/lib/session";

type State = "pending" | "approved" | "rejected" | "expired" | "used";
const route = useRoute();
const tabs: { state: State; label: string }[] = [
  { state: "pending", label: "Waiting" },
  { state: "approved", label: "Approved" },
  { state: "used", label: "Done" },
  { state: "rejected", label: "Rejected" },
  { state: "expired", label: "Expired" },
];
const state = computed<State>(() => (tabs.some((t) => t.state === route.query.state) ? (route.query.state as State) : "pending"));
const round = ref(0);
const list = usePaged(
  () => `${session.user?.login}#${state.value}#${round.value}`,
  (cursor) => call(api.GET("/user/approvals", { params: { query: { state: state.value, limit: 30, ...(cursor ? { cursor } : {}) } } })),
);
const agent = computed(() => session.user?.kind === "agent");
const decided = (_: Approval) => round.value++;
const empty: Record<State, string> = {
  pending: "Nothing waiting for you.",
  approved: "Nothing approved and not yet done.",
  used: "Nothing done yet.",
  rejected: "Nothing rejected.",
  expired: "Nothing expired.",
};
</script>

<template>
  <div class="container page narrow stack">
    <h1 class="h1">Approvals</h1>
    <p class="secondary intro">
      <template v-if="agent">The requests you made that wait on {{ session.user?.on_behalf_of }}. Once approved, repeat the call with its Approval-Id.</template>
      <template v-else>Some things your agents do wait for your yes: merging, deleting or renaming branches, changing repositories. Approving lets the agent do that one thing, once.</template>
    </p>
    <nav class="tabs" aria-label="Approvals">
      <RouterLink
        v-for="t in tabs"
        :key="t.state"
        :to="{ query: t.state === 'pending' ? {} : { state: t.state } }"
        class="tab"
        :class="{ active: state === t.state }"
        :aria-current="state === t.state ? 'page' : undefined"
        >{{ t.label }}</RouterLink
      >
    </nav>
    <ErrorState v-if="list.error" :error="list.error" />
    <Loading v-else-if="list.loading" />
    <p v-else-if="!list.items.length" class="box box-empty">{{ empty[state] }}</p>
    <div v-else class="stack">
      <ApprovalCard v-for="a in list.items" :key="a.id" :a="a" @decided="decided" />
    </div>
    <LoadMore v-if="list.next" :loading="list.loadingMore" @more="list.more" />
  </div>
</template>

<style scoped>
.narrow {
  max-width: 880px;
}

.h1 {
  margin: 0;
  font-size: var(--font-size-h2);
  font-weight: normal;
}

.intro {
  margin: 0;
}
</style>
