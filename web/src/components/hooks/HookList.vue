<script setup lang="ts">
// A repo's or an org's webhooks: where each posts, what it is sent and
// whether it is on.
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { describeEvents } from "@/lib/hooks";
import type { HookScope } from "@/lib/hookScope";
import { usePaged } from "@/lib/paged";

const props = defineProps<{ scope: HookScope; scopeKey: string; canWrite: boolean }>();
const hooks = usePaged(() => props.scopeKey, (cursor) => props.scope.list(cursor));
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
      <RouterLink v-if="canWrite" :to="scope.hookLink()" class="btn btn-small btn-primary">Add webhook</RouterLink>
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
          <RouterLink :to="scope.hookLink(h.id)" class="url strong ellipsis" :title="h.url">{{ host(h.url) }}</RouterLink>
          <p class="small muted ellipsis">
            {{ describeEvents(h.events) }}<template v-if="!h.active"> · <strong>off</strong></template> · added
            <template v-if="h.created_by">by {{ h.created_by.login }}</template> <RelTime :at="h.created_at" />
          </p>
        </div>
        <RouterLink :to="scope.hookLink(h.id)" class="btn btn-small">{{ canWrite ? "Edit" : "View" }}</RouterLink>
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
