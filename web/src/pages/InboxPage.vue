<script setup lang="ts">
// Your inbox: the issues and pull requests something happened on, each
// once. Opening one marks it read (FollowThread.vue).
import { computed, ref, watch } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import Avatar from "@/components/Avatar.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { call } from "@/lib/load";
import { callSettled, failure } from "@/lib/mutate";
import { byWhom, icon, link, reason, refreshUnread, subjectTitle, unread, what, where, type Notification } from "@/lib/notifications";
import { usePaged } from "@/lib/paged";
import { session } from "@/lib/session";

type Tab = "inbox" | "unread" | "done";
const route = useRoute();
const tabs: { state: Tab; label: string }[] = [
  { state: "inbox", label: "Inbox" },
  { state: "unread", label: "Unread" },
  { state: "done", label: "Done" },
];
const state = computed<Tab>(() => (tabs.some((t) => t.state === route.query.state) ? (route.query.state as Tab) : "inbox"));
const round = ref(0);
const list = usePaged<Notification>(
  () => `${session.user?.login}#${state.value}#${round.value}`,
  (cursor) => call(api.GET("/user/notifications", { params: { query: { state: state.value, limit: 30, ...(cursor ? { cursor } : {}) } } })),
);
void refreshUnread(true);
// The header's poll found more: show it, unless further pages are open.
watch(
  () => unread.value.count,
  (n, old) => {
    if (n > old && !list.loading && list.items.length <= 30) round.value++;
  },
);
const empty: Record<Tab, string> = { inbox: "Nothing new.", unread: "Nothing unread.", done: "Nothing marked done." };

const busy = ref(false);
const error = ref("");
async function act(f: () => Promise<unknown>) {
  busy.value = true;
  error.value = "";
  try {
    await f();
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
    void refreshUnread(true);
  }
}
const mark = (n: Notification, to: "read" | "done") =>
  act(async () => {
    const r = await callSettled(
      api.PATCH("/user/notifications/{notification_id}", { params: { path: { notification_id: n.id } }, body: { state: to, seen: n.updated_at } }),
    );
    if (!r.marked) return void round.value++; // something came since: show it
    if (to === "done" || state.value === "unread") list.items = list.items.filter((x) => x.id !== n.id);
    else n.state = to;
  });
const markAll = (to: "read" | "done") =>
  act(async () => {
    const newest = list.items[0];
    if (!newest) return;
    await callSettled(api.PUT("/user/notifications", { body: { state: to, seen: newest.updated_at } }));
    round.value++;
  });
</script>

<template>
  <div class="container page narrow stack">
    <div class="top">
      <h1 class="h1">Notifications</h1>
      <template v-if="state !== 'done' && list.items.length">
        <button type="button" class="btn btn-small" :disabled="busy" @click="markAll('read')"><Icon name="check" />Mark all read</button>
        <button type="button" class="btn btn-small" :disabled="busy" @click="markAll('done')">Mark all done</button>
      </template>
    </div>
    <nav class="tabs" aria-label="Notifications">
      <RouterLink
        v-for="t in tabs"
        :key="t.state"
        :to="{ query: t.state === 'inbox' ? {} : { state: t.state } }"
        class="tab"
        :class="{ active: state === t.state }"
        :aria-current="state === t.state ? 'page' : undefined"
        >{{ t.label }}</RouterLink
      >
    </nav>
    <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
    <ErrorState v-if="list.error" :error="list.error" />
    <Loading v-else-if="list.loading" />
    <p v-else-if="!list.items.length" class="box box-empty">{{ empty[state] }}</p>
    <ul v-else class="box rows">
      <li v-for="n in list.items" :key="n.id" class="row" :class="{ unread: n.state === 'unread' }">
        <Icon :name="icon(n).name" :class="icon(n).cls" :label="icon(n).label" />
        <div class="main">
          <span class="muted small">{{ where(n) }}</span>
          <RouterLink :to="link(n)" class="title">{{ subjectTitle(n) }}<span v-if="n.state === 'unread'" class="sr-only"> (unread)</span></RouterLink>
          <span class="small secondary line">
            <Avatar :name="byWhom(n)" :src="n.access_kind === 'storage' ? undefined : n.actor.avatar_url" :size="16" />
            <span><strong>{{ byWhom(n) }}</strong> {{ what(n) }} <RelTime :at="n.updated_at" /> · {{ reason(n) }}</span>
          </span>
        </div>
        <button v-if="n.state === 'unread'" type="button" class="btn btn-small icon-btn" :disabled="busy" :aria-label="`Mark ${subjectTitle(n)} read`" title="Mark read" @click="mark(n, 'read')"><Icon name="eye" /></button>
        <button v-if="n.state !== 'done'" type="button" class="btn btn-small icon-btn" :disabled="busy" :aria-label="`Mark ${subjectTitle(n)} done`" title="Mark done" @click="mark(n, 'done')"><Icon name="check" /></button>
      </li>
    </ul>
    <LoadMore v-if="list.next" :loading="list.loadingMore" @more="list.more" />
  </div>
</template>

<style scoped>
.merged {
  color: var(--color-text-link);
}

.narrow {
  max-width: 880px;
}

.top {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.h1 {
  flex: 1;
  margin: 0;
  font-size: var(--font-size-h2);
  font-weight: normal;
}

.rows {
  margin: 0;
  padding: 0;
  list-style: none;
}

.row {
  display: flex;
  align-items: flex-start;
  gap: var(--space-3);
  padding: var(--space-3) var(--space-4);
  border-left: 3px solid transparent;
}

.row + .row {
  border-top: var(--border-width) solid var(--color-border-subtle);
}

.row.unread {
  border-left-color: var(--color-accent-bg);
}

.row.unread .title {
  font-weight: var(--font-weight-semibold);
}

.main {
  display: flex;
  flex: 1;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
  overflow-wrap: anywhere;
}

.line {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}
</style>
