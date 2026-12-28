<script setup lang="ts">
// Your Hagane conversation (CH4 part two): your inbox's entries whose
// reason you route to chat, newest at the bottom, live. It keeps nothing of
// its own: marking one read or done here marks the inbox's entry.
import { computed, onBeforeUnmount, ref } from "vue";
import { api } from "@/api/client";
import Avatar from "@/components/Avatar.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { followInbox } from "@/lib/chat";
import { call } from "@/lib/load";
import { callSettled, failure } from "@/lib/mutate";
import { byWhom, icon, link, reason, refreshUnread, subjectTitle, what, where, type Notification } from "@/lib/notifications";
import { usePaged } from "@/lib/paged";
import { session } from "@/lib/session";

const round = ref(0);
const list = usePaged<Notification>(
  () => `${session.user?.login}#hagane#${round.value}`,
  (cursor) => call(api.GET("/user/notifications", { params: { query: { route: "chat", limit: 30, ...(cursor ? { cursor } : {}) } } })),
);
// The page lists newest first; a conversation reads down to the newest.
const shown = computed(() => [...list.items].reverse());
const live = followInbox(() => {
  if (list.items.length <= 30) round.value++;
});
onBeforeUnmount(() => live.close());

const busy = ref(false);
const error = ref("");
async function mark(n: Notification, to: "read" | "done") {
  busy.value = true;
  error.value = "";
  try {
    const r = await callSettled(
      api.PATCH("/user/notifications/{notification_id}", { params: { path: { notification_id: n.id } }, body: { state: to, seen: n.updated_at } }),
    );
    if (!r.marked) round.value++;
    else if (to === "done") list.items = list.items.filter((x) => x.id !== n.id);
    else n.state = to;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
    void refreshUnread(true);
  }
}
</script>

<template>
  <div class="container page narrow stack">
    <div class="top">
      <h1 class="h1"><Icon name="hubot" /> Hagane</h1>
      <RouterLink :to="{ name: 'user-chat' }" class="small">What shows here</RouterLink>
    </div>
    <p class="small secondary">What your inbox has for you that you route to chat: mentions, review requests, assignments, direct messages and access, unless you chose otherwise. Everything stays in your <RouterLink :to="{ name: 'inbox' }">inbox</RouterLink> too.</p>
    <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
    <ErrorState v-if="list.error" :error="list.error" />
    <Loading v-else-if="list.loading" />
    <p v-else-if="!list.items.length" class="box box-empty">Nothing for you here.</p>
    <template v-else>
      <LoadMore v-if="list.next" :loading="list.loadingMore" label="Earlier" @more="list.more" />
      <ul class="box rows" role="log" aria-label="Your Hagane conversation">
        <li v-for="n in shown" :key="n.id" class="row" :class="{ unread: n.state === 'unread' }">
          <Icon :name="icon(n).name" :class="icon(n).cls" :label="icon(n).label" />
          <div class="main">
            <span class="small secondary line">
              <Avatar :name="byWhom(n)" :src="n.access_kind === 'storage' ? undefined : n.actor.avatar_url" :size="16" />
              <span><strong>{{ byWhom(n) }}</strong> {{ what(n) }} · {{ reason(n) }} · <RelTime :at="n.updated_at" /></span>
            </span>
            <RouterLink :to="link(n)" class="title">{{ subjectTitle(n) }}<span v-if="n.state === 'unread'" class="sr-only"> (unread)</span></RouterLink>
            <span class="muted small">{{ where(n) }}</span>
          </div>
          <button v-if="n.state === 'unread'" type="button" class="btn btn-small icon-btn" :disabled="busy" :aria-label="`Mark ${subjectTitle(n)} read`" title="Mark read" @click="mark(n, 'read')"><Icon name="eye" /></button>
          <button v-if="n.state !== 'done'" type="button" class="btn btn-small icon-btn" :disabled="busy" :aria-label="`Mark ${subjectTitle(n)} done`" title="Mark done" @click="mark(n, 'done')"><Icon name="check" /></button>
        </li>
      </ul>
    </template>
  </div>
</template>

<style scoped>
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
  gap: var(--space-2);
  padding: var(--space-3);
  border-top: 1px solid var(--color-border-muted);
}

.row:first-child {
  border-top: 0;
}

.row.unread .title {
  font-weight: 600;
}

.main {
  flex: 1;
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
  min-width: 0;
}

.line {
  display: flex;
  align-items: center;
  gap: var(--space-1);
}
</style>
