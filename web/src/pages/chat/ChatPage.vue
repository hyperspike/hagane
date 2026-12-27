<script setup lang="ts">
// Chat (CH2, CH3): your conversations with what you haven't read, your
// invitations, starting a direct conversation, the channels of an org you
// can join, and making a channel.
import { computed, onBeforeUnmount, ref, watch } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import type { Organization } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { chatSettings, followInbox, loadChatSettings, parseLogins } from "@/lib/chat";
import { channelSlug, conversationTitle, totalUnread, validChannel } from "@/lib/chatchannels";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { myOrgs } from "@/lib/orgs";
import { usePaged } from "@/lib/paged";
import { session } from "@/lib/session";

type S = components["schemas"];
type Conversation = S["Conversation"];
type Invitation = S["ChatInvitation"];

const router = useRouter();
const round = ref(0);
void loadChatSettings();
const list = usePaged<Conversation>(
  () => `${session.user?.login}#${round.value}`,
  (cursor) => call(api.GET("/user/conversations", { params: { query: { limit: 50, ...(cursor ? { cursor } : {}) } } })),
);
// Your Hagane conversation (CH4 part two): what you route to chat, unread.
const haganeRound = ref(0);
const hagane = useLoad(
  () => `${session.user?.login}#hagane#${haganeRound.value}`,
  () => call(api.GET("/user/notifications/count", { params: { query: { route: "chat" } } })),
);
const live = followInbox(() => haganeRound.value++);
onBeforeUnmount(() => live.close());
const unread = computed(() => totalUnread(list.items) + (hagane.data?.unread ?? 0));
const invitations = useLoad(
  () => `${session.user?.login}#${round.value}`,
  async () => (await call(api.GET("/user/chat/invitations"))).items,
);

// Who is in each direct conversation you're invited to (CH3), which you
// can't read until you accept.
const directPeople = useLoad(
  () => `${session.user?.login}#${round.value}#direct`,
  async () => new Map((await call(api.GET("/user/chat/invitations/direct"))).items.map((i) => [i.id, i])),
);
const others = (id: string) =>
  (directPeople.data?.get(id)?.people ?? [])
    .map((p) => p.login)
    .filter((l) => l !== session.user?.login)
    .join(", ");

// Starting a direct conversation (CH3): the same people again open the one
// you have.
const people = ref("");
const startDirect = () =>
  act(async () => {
    const logins = parseLogins(people.value);
    if (!logins.length) return;
    const c = await call(api.POST("/user/conversations", { body: { people: logins } }));
    people.value = "";
    await router.push({ name: "chat-conversation", params: { id: c.id } });
  });

const orgs = ref<Organization[]>([]);
const org = ref("");
void myOrgs().then((o) => {
  orgs.value = o;
  if (!org.value && o[0]) org.value = o[0].login;
});
const channels = useLoad(
  () => `${org.value}#${round.value}`,
  async () => (org.value ? (await call(api.GET("/orgs/{org}/channels", { params: { path: { org: org.value } } }))).items : []),
);

const error = ref("");
const busy = ref(false);
async function act(f: () => Promise<unknown>) {
  busy.value = true;
  error.value = "";
  try {
    await f();
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const answer = (i: Invitation, accept: boolean) =>
  act(async () => {
    const path = { invitation_id: i.id };
    if (accept) {
      await call(api.POST("/user/chat/invitations/{invitation_id}/accept", { params: { path } }));
      await router.push({ name: "chat-conversation", params: { id: i.conversation_id } });
    } else await call(api.POST("/user/chat/invitations/{invitation_id}/decline", { params: { path } }));
  });
const join = (c: Conversation) =>
  act(async () => {
    const login = session.user?.login;
    if (!login) return;
    await call(api.PUT("/conversations/{conversation_id}/members/{login}", { params: { path: { conversation_id: c.id, login } }, body: { role: "member" } }));
  });

// Making a channel.
const draft = ref({ name: "", topic: "", private: false, team: "" });
watch(
  () => draft.value.name,
  (n) => {
    const s = channelSlug(n);
    if (s !== n) draft.value.name = s;
  },
);
const create = () =>
  act(async () => {
    const c = await call(
      api.POST("/orgs/{org}/channels", {
        params: { path: { org: org.value } },
        body: { name: draft.value.name, topic: draft.value.topic, private: draft.value.private, ...(draft.value.team ? { team: draft.value.team } : {}) },
      }),
    );
    draft.value = { name: "", topic: "", private: false, team: "" };
    await router.push({ name: "chat-conversation", params: { id: c.id } });
  });
</script>

<template>
  <div class="container page narrow stack">
    <h1 class="h1">Chat<span v-if="unread" class="counter" :aria-label="`${unread} unread`">{{ unread }}</span></h1>
    <p v-if="chatSettings?.chat_off" class="box box-empty">
      You turned chat off. <RouterLink :to="{ name: 'user-chat' }">Turn it on in your settings</RouterLink>.
    </p>
    <template v-else>
      <p v-if="error" class="text-danger" role="alert">{{ error }}</p>

      <section v-if="invitations.data?.length" aria-labelledby="h-invitations" class="stack-sm">
        <h2 id="h-invitations" class="h2">Invitations</h2>
        <ul class="box rows">
          <li v-for="i in invitations.data" :key="i.id" class="row">
            <Icon :name="i.kind === 'direct' ? 'person' : 'lock'" />
            <div v-if="i.kind === 'direct'" class="main">
              <strong>Direct conversation{{ others(i.id) ? ` with ${others(i.id)}` : "" }}</strong>
              <span class="small secondary">{{ i.inviter?.login ?? "Someone" }} invited you · <RelTime :at="i.created_at" /></span>
            </div>
            <div v-else class="main">
              <strong>{{ i.org }}{{ i.team ? `/${i.team}` : "" }} #{{ i.name }}</strong>
              <span class="small secondary">{{ i.inviter?.login ?? "Someone" }} invited you as {{ i.role }} · <RelTime :at="i.created_at" /></span>
            </div>
            <button type="button" class="btn btn-small btn-primary" :disabled="busy" @click="answer(i, true)">Accept</button>
            <button type="button" class="btn btn-small" :disabled="busy" @click="answer(i, false)">Decline</button>
          </li>
        </ul>
      </section>

      <form v-if="session.user?.kind === 'user'" class="box new stack-sm" @submit.prevent="startDirect">
        <label for="chat-people" class="h2">New direct conversation</label>
        <div class="top">
          <input id="chat-people" v-model="people" class="input" placeholder="logins, such as dave, erin" :disabled="busy" />
          <button type="submit" class="btn btn-primary" :disabled="busy || !people.trim()">Start</button>
        </div>
        <span class="small secondary">Up to eight others of your enterprise. The same people again open the conversation you have.</span>
      </form>

      <section aria-labelledby="h-yours" class="stack-sm">
        <h2 id="h-yours" class="h2">Your conversations</h2>
        <ul class="box rows">
          <li class="row" :class="{ unread: hagane.data?.unread }">
            <Icon name="hubot" />
            <div class="main">
              <RouterLink :to="{ name: 'chat-hagane' }" class="title">Hagane</RouterLink>
              <span class="small secondary">Your mentions, review requests, assignments and the like, from your inbox</span>
            </div>
            <span v-if="hagane.data?.unread" class="counter" :aria-label="`${hagane.data.unread}${hagane.data.more ? '+' : ''} unread`">{{ hagane.data.unread }}{{ hagane.data.more ? "+" : "" }}</span>
          </li>
        </ul>
        <ErrorState v-if="list.error" :error="list.error" />
        <Loading v-else-if="list.loading" />
        <p v-else-if="!list.items.length" class="box box-empty">You aren't in any conversation yet. Start one, join a channel below, or make one.</p>
        <ul v-else class="box rows">
          <li v-for="c in list.items" :key="c.id" class="row" :class="{ unread: c.unread }">
            <Icon :name="c.kind === 'direct' ? 'person' : c.private ? 'lock' : 'comment-discussion'" />
            <div class="main">
              <RouterLink :to="{ name: 'chat-conversation', params: { id: c.id } }" class="title">{{ conversationTitle(c, session.user?.login) }}</RouterLink>
              <span class="small secondary">
                <template v-if="c.archived">Archived · </template>
                <template v-if="c.last_message_at">Last message <RelTime :at="c.last_message_at" /></template>
                <template v-else>No messages yet</template>
              </span>
            </div>
            <span v-if="c.unread" class="counter" :aria-label="`${c.unread} unread`">{{ c.unread }}</span>
          </li>
        </ul>
        <LoadMore v-if="list.next" :loading="list.loadingMore" @more="list.more" />
      </section>

      <section v-if="orgs.length" aria-labelledby="h-browse" class="stack-sm">
        <div class="top">
          <h2 id="h-browse" class="h2">Channels of</h2>
          <label for="chat-org" class="sr-only">Organization</label>
          <select id="chat-org" v-model="org" class="input select">
            <option v-for="o in orgs" :key="o.login" :value="o.login">{{ o.login }}</option>
          </select>
        </div>
        <ErrorState v-if="channels.error" :error="channels.error" />
        <Loading v-else-if="channels.loading" />
        <p v-else-if="!channels.data?.length" class="box box-empty">No channels you can see.</p>
        <ul v-else class="box rows">
          <li v-for="c in channels.data" :key="c.id" class="row">
            <Icon :name="c.private ? 'lock' : 'comment-discussion'" />
            <div class="main">
              <RouterLink :to="{ name: 'chat-conversation', params: { id: c.id } }" class="title">#{{ c.name }}</RouterLink>
              <span class="small secondary">
                <template v-if="c.team">{{ c.team }}'s · </template>
                {{ c.members ?? 0 }} member{{ c.members === 1 ? "" : "s" }}
                <template v-if="c.archived"> · archived</template>
                <template v-if="!c.viewer_can.read"> · you manage it, but only its members read it</template>
              </span>
              <span v-if="c.topic" class="small">{{ c.topic }}</span>
            </div>
            <button v-if="c.viewer_can.join" type="button" class="btn btn-small" :disabled="busy" @click="join(c)">Join</button>
          </li>
        </ul>

        <details class="box new">
          <summary>New channel in {{ org }}</summary>
          <form class="stack-sm" @submit.prevent="create">
            <label for="ch-name">Name</label>
            <input id="ch-name" v-model="draft.name" class="input" maxlength="80" required placeholder="releases" />
            <label for="ch-topic">Topic</label>
            <input id="ch-topic" v-model="draft.topic" class="input" maxlength="250" />
            <label for="ch-team">Team (optional: its members, nested teams included, read it)</label>
            <input id="ch-team" v-model="draft.team" class="input" maxlength="64" placeholder="team-slug" />
            <label class="check"><input v-model="draft.private" type="checkbox" /> Private: only people you invite read it</label>
            <div>
              <button type="submit" class="btn btn-primary" :disabled="busy || !validChannel(draft.name)">Create channel</button>
            </div>
          </form>
        </details>
      </section>
    </template>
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

.h2 {
  margin: 0;
  font-size: var(--font-size-h4, 1rem);
  font-weight: var(--font-weight-semibold);
}

.counter {
  margin-left: var(--space-2);
}

.top {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.select {
  width: auto;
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

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.new {
  padding: var(--space-3) var(--space-4);
}

.check {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}
</style>
