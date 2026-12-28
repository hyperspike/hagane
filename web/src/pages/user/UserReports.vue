<script setup lang="ts">
// Your settings › Your reports: what you reported, and whether it's been
// decided. Who decided and how is for its triagers, not for you.
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import LoadMore from "@/components/LoadMore.vue";
import AbuseReportItem from "@/components/moderation/AbuseReportItem.vue";
import { call } from "@/lib/load";
import { reportsChanged } from "@/lib/moderation";
import { usePaged } from "@/lib/paged";
import { session } from "@/lib/session";

const list = usePaged(
  () => `${session.user?.login}#reports#${reportsChanged.value}`,
  (cursor) => call(api.GET("/user/abuse-reports", { params: { query: { limit: 50, ...(cursor ? { cursor } : {}) } } })),
);
</script>

<template>
  <div class="stack">
    <h2 class="title">Your reports</h2>
    <p class="secondary intro">
      What you've reported, newest first. Abuse and off-topic posts go to the repository's maintainers; everything else to the enterprise's admins. You may send ten an
      hour.
    </p>
    <section class="box" aria-label="Your reports">
      <ErrorState v-if="list.error" :error="list.error" />
      <Loading v-else-if="list.loading" />
      <p v-else-if="!list.items.length" class="box-empty">You haven't reported anything.</p>
      <ul v-else class="list">
        <AbuseReportItem v-for="r in list.items" :key="r.id" :report="r" as="viewer" />
      </ul>
      <LoadMore v-if="list.next" :loading="list.loadingMore" @more="list.more" />
    </section>
  </div>
</template>

<style scoped>
.title {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro {
  margin: 0;
}
</style>
