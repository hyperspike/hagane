<script setup lang="ts">
// Settings › Webhooks: the repo's hooks, each with where it posts, what
// it is sent and whether it is on.
import { computed } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { describeEvents } from "@/lib/hooks";
import { hookLink } from "@/lib/links";
import { call } from "@/lib/load";
import { usePaged } from "@/lib/paged";
import { useRepo } from "@/lib/repo";

const { ref: repoRef, repo } = useRepo();
const canWrite = computed(() => !repo.data?.archived && !!repo.data?.viewer_permissions?.includes("repo.webhooks.write"));
const hooks = usePaged(
  () => `${repoRef.value.owner}/${repoRef.value.repo}`,
  (cursor) => call(api.GET("/repos/{owner}/{repo}/hooks", { params: { path: repoRef.value, query: { limit: 50, ...(cursor ? { cursor } : {}) } } })),
);
const host = (url: string) => {
  try {
    return new URL(url).host;
  } catch {
    return url;
  }
};
</script>

<template>
  <section class="box" aria-labelledby="hooks-h">
    <header class="box-header head">
      <h2 id="hooks-h" class="h">Webhooks</h2>
      <RouterLink v-if="canWrite" :to="hookLink(repoRef)" class="btn btn-small btn-primary">Add webhook</RouterLink>
    </header>
    <p class="intro secondary small">
      Hagane sends a signed POST to each hook's address for the events it subscribes to, retrying for about a day. A hook is sent only what the
      person who made it may read.
    </p>
    <ErrorState v-if="hooks.error" :error="hooks.error" />
    <Loading v-else-if="hooks.loading" />
    <p v-else-if="!hooks.items.length" class="box-empty">No webhooks yet.</p>
    <ul v-else class="list">
      <li v-for="h in hooks.items" :key="h.id" class="box-row hook">
        <Icon :name="h.active ? 'webhook' : 'eye-closed'" :class="h.active ? 'secondary' : 'muted'" :label="h.active ? 'On' : 'Off'" />
        <div class="main">
          <RouterLink :to="hookLink(repoRef, h.id)" class="url strong ellipsis" :title="h.url">{{ host(h.url) }}</RouterLink>
          <p class="small muted ellipsis">
            {{ describeEvents(h.events) }}<template v-if="!h.active"> · <strong>off</strong></template> · added
            <template v-if="h.created_by">by {{ h.created_by.login }}</template> <RelTime :at="h.created_at" />
          </p>
        </div>
        <RouterLink :to="hookLink(repoRef, h.id)" class="btn btn-small">{{ canWrite ? "Edit" : "View" }}</RouterLink>
      </li>
    </ul>
    <LoadMore v-if="hooks.next" :loading="hooks.loadingMore" @more="hooks.more" />
  </section>
</template>

<style scoped>
.head {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.intro {
  margin: 0;
  padding: var(--space-3) var(--space-4);
  border-bottom: var(--border-width) solid var(--color-border-subtle);
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.hook {
  gap: var(--space-3);
}

.main {
  flex: 1;
  min-width: 0;
}

.main p {
  margin: 0;
}

.url {
  display: block;
}
</style>
