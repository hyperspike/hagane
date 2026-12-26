<script setup lang="ts">
// A conversation's page (CH2): a channel's messages, as an issue's thread
// shows them, and beside them its settings, members and invitations for
// those who manage it. An org's owner who manages a private channel sees
// its settings, not its messages. A direct conversation (CH3) shows its
// people and pending invitations; any member adds someone or leaves.
import { computed, ref } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import ChatMessages from "@/components/chat/ChatMessages.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { loadChatSettings } from "@/lib/chat";
import { channelSlug, conversationTitle, validChannel } from "@/lib/chatchannels";
import { conversationOps } from "@/lib/chatops";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { session } from "@/lib/session";

type S = components["schemas"];

const route = useRoute();
const router = useRouter();
const id = computed(() => String(route.params.id));
const round = ref(0);
void loadChatSettings();
const conv = useLoad(
  () => `${id.value}#${round.value}`,
  () => call(api.GET("/conversations/{conversation_id}", { params: { path: { conversation_id: id.value } } })),
);
const ops = computed(() => conversationOps(id.value, conv.data?.kind));
const path = () => ({ conversation_id: id.value });
const c = computed(() => conv.data);
const isAdmin = computed(() => c.value?.role === "admin");

const members = useLoad(
  () => `${id.value}#${round.value}#${c.value?.viewer_can.read}`,
  async () => (c.value?.viewer_can.read && c.value.kind === "channel" ? (await call(api.GET("/conversations/{conversation_id}/members", { params: { path: path() } }))).items : []),
);
const invitations = useLoad(
  () => `${id.value}#${round.value}#${c.value?.private}#${c.value?.viewer_can.manage}`,
  async (): Promise<S["ChatInvitation"][]> =>
    c.value?.private && c.value.viewer_can.manage && c.value.viewer_can.read
      ? (await call(api.GET("/conversations/{conversation_id}/invitations", { params: { path: path() } }))).items
      : [],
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

const me = () => session.user?.login ?? "";
const join = () => act(() => call(api.PUT("/conversations/{conversation_id}/members/{login}", { params: { path: { ...path(), login: me() } }, body: { role: "member" } })));
const leave = () => act(() => call(api.DELETE("/conversations/{conversation_id}/members/{login}", { params: { path: { ...path(), login: me() } } })));
// Muting tells you only of messages that name you (CH4).
const mute = (m: boolean) => act(() => call(api.PUT("/conversations/{conversation_id}/mute", { params: { path: path() }, body: { muted: m } })));

// Settings.
const edit = ref<{ name: string; topic: string; repository: string } | undefined>();
function startEdit() {
  if (!c.value) return;
  edit.value = { name: c.value.name, topic: c.value.topic, repository: (c.value.repository ?? "").split("/")[1] ?? "" };
}
const save = () =>
  act(async () => {
    const e = edit.value;
    if (!e) return;
    await call(api.PATCH("/conversations/{conversation_id}", { params: { path: path() }, body: { name: channelSlug(e.name), topic: e.topic, repository: e.repository } }));
    edit.value = undefined;
  });
const setPrivate = (p: boolean) => act(() => call(api.PATCH("/conversations/{conversation_id}", { params: { path: path() }, body: { private: p } })));
const archive = (a: boolean) => act(() => call(api.PATCH("/conversations/{conversation_id}", { params: { path: path() }, body: { archived: a } })));
const remove = () =>
  act(async () => {
    if (!window.confirm(`Delete #${c.value?.name}? Nobody will read it afterwards.`)) return;
    await call(api.DELETE("/conversations/{conversation_id}", { params: { path: path() } }));
    await router.push({ name: "chat" });
  });

// People.
const who = ref("");
const add = () =>
  act(async () => {
    const login = who.value.trim();
    if (!login) return;
    if (c.value?.private) await call(api.POST("/conversations/{conversation_id}/invitations", { params: { path: path() }, body: { login, role: "member" } }));
    else await call(api.PUT("/conversations/{conversation_id}/members/{login}", { params: { path: { ...path(), login } }, body: { role: "member" } }));
    who.value = "";
  });
const setRole = (login: string, role: "member" | "admin") =>
  act(() => call(api.PUT("/conversations/{conversation_id}/members/{login}", { params: { path: { ...path(), login } }, body: { role } })));
const takeOut = (login: string) => act(() => call(api.DELETE("/conversations/{conversation_id}/members/{login}", { params: { path: { ...path(), login } } })));
const withdraw = (iid: string) =>
  act(() => call(api.DELETE("/conversations/{conversation_id}/invitations/{invitation_id}", { params: { path: { ...path(), invitation_id: iid } } })));
// A direct conversation's people (CH3).
const directWho = ref("");
const addDirect = () =>
  act(async () => {
    const login = directWho.value.replace(/^@/, "").trim();
    if (!login) return;
    await call(api.POST("/user/conversations/{conversation_id}/people", { params: { path: path() }, body: { login } }));
    directWho.value = "";
  });
const withdrawDirect = (iid: string) => act(() => call(api.DELETE("/user/chat/invitations/direct/{invitation_id}", { params: { path: { invitation_id: iid } } })));
const leaveDirect = () =>
  act(async () => {
    if (!window.confirm("Leave this conversation? You won't read it again unless someone adds you.")) return;
    await call(api.DELETE("/user/conversations/{conversation_id}/membership", { params: { path: path() } }));
    await router.push({ name: "chat" });
  });
const canPeople = computed(() => !!c.value && c.value.viewer_can.read && (c.value.private ? isAdmin.value : c.value.viewer_can.manage));
</script>

<template>
  <div class="container page stack">
    <ErrorState v-if="conv.error" :error="conv.error" />
    <Loading v-else-if="conv.loading && !c" />
    <template v-else-if="c">
      <div class="top">
        <RouterLink :to="{ name: 'chat' }" class="back" aria-label="All conversations"><Icon name="arrow-left" /></RouterLink>
        <h1 class="h1"><Icon v-if="c.private" name="lock" label="Private" /> {{ conversationTitle(c, session.user?.login) }}</h1>
        <button v-if="c.role || c.kind === 'direct'" type="button" class="btn btn-small" :disabled="busy" :aria-pressed="c.muted ?? false"
          :title="c.muted ? 'Muted: only messages that name you tell you' : 'Tell me only of messages that name me'" @click="mute(!c.muted)">
          <Icon name="bell" />{{ c.muted ? "Unmute" : "Mute" }}
        </button>
        <button v-if="c.viewer_can.join" type="button" class="btn btn-small btn-primary" :disabled="busy" @click="join">Join</button>
        <button v-else-if="c.role && c.kind === 'channel'" type="button" class="btn btn-small" :disabled="busy" @click="leave">Leave</button>
        <button v-else-if="c.kind === 'direct'" type="button" class="btn btn-small" :disabled="busy" @click="leaveDirect">Leave</button>
      </div>
      <p v-if="c.topic" class="secondary topic">{{ c.topic }}</p>
      <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
      <div class="layout">
        <main class="main">
          <ChatMessages
            v-if="c.viewer_can.read"
            :ops="ops"
            :conversation-id="c.id"
            :can-write="c.viewer_can.write"
            :last-pos="c.last_pos"
            :read-pos="c.read_pos"
            :label="conversationTitle(c, session.user?.login)"
            tall
          >
            <template #readonly>
              <p v-if="c.archived" class="small secondary">This channel is archived: it can be read, not written.</p>
            </template>
          </ChatMessages>
          <p v-else class="box box-empty">You manage this channel, but only its members read it.</p>
        </main>
        <aside v-if="c.kind === 'channel'" class="side stack-sm">
          <section v-if="c.viewer_can.manage" class="side-section stack-sm" aria-labelledby="h-settings">
            <h2 id="h-settings" class="h2">Settings</h2>
            <form v-if="edit" class="stack-sm" @submit.prevent="save">
              <label for="cs-name">Name</label>
              <input id="cs-name" v-model="edit.name" class="input" maxlength="80" />
              <label for="cs-topic">Topic</label>
              <input id="cs-topic" v-model="edit.topic" class="input" maxlength="250" />
              <label for="cs-repo">Default repository, for agent tasks</label>
              <input id="cs-repo" v-model="edit.repository" class="input" maxlength="100" :placeholder="c.org ? `a repository of ${c.org}` : ''" />
              <div class="row-actions">
                <button type="submit" class="btn btn-small btn-primary" :disabled="busy || !validChannel(channelSlug(edit.name))">Save</button>
                <button type="button" class="btn btn-small" @click="edit = undefined">Cancel</button>
              </div>
            </form>
            <template v-else>
              <p v-if="c.repository" class="small">Default repository: {{ c.repository }}</p>
              <div class="row-actions">
                <button type="button" class="btn btn-small" @click="startEdit"><Icon name="pencil" />Edit</button>
                <button v-if="isAdmin" type="button" class="btn btn-small" :disabled="busy" @click="setPrivate(!c.private)">Make {{ c.private ? "open" : "private" }}</button>
                <button type="button" class="btn btn-small" :disabled="busy" @click="archive(!c.archived)"><Icon name="archive" />{{ c.archived ? "Unarchive" : "Archive" }}</button>
                <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="remove"><Icon name="trash" />Delete</button>
              </div>
            </template>
          </section>

          <section v-if="c.viewer_can.read" class="side-section stack-sm" aria-labelledby="h-members">
            <h2 id="h-members" class="h2">Members<span class="counter">{{ c.members ?? 0 }}</span></h2>
            <ul class="plain-list">
              <li v-for="m in members.data ?? []" :key="m.principal.login" class="member small">
                <span class="grow">{{ m.principal.login }}<span v-if="m.role === 'admin'" class="secondary"> · admin</span></span>
                <template v-if="canPeople && m.principal.login !== session.user?.login">
                  <button type="button" class="link-button" :disabled="busy" @click="setRole(m.principal.login, m.role === 'admin' ? 'member' : 'admin')">
                    {{ m.role === "admin" ? "Make member" : "Make admin" }}
                  </button>
                  <button type="button" class="link-button" :disabled="busy" :aria-label="`Remove ${m.principal.login}`" @click="takeOut(m.principal.login)"><Icon name="x" /></button>
                </template>
              </li>
            </ul>
            <form v-if="canPeople && !c.archived" class="row-actions" @submit.prevent="add">
              <label for="cs-who" class="sr-only">{{ c.private ? "Invite" : "Add" }} by login</label>
              <input id="cs-who" v-model="who" class="input" maxlength="100" placeholder="login" />
              <button type="submit" class="btn btn-small" :disabled="busy || !who.trim()"><Icon name="person-add" />{{ c.private ? "Invite" : "Add" }}</button>
            </form>
          </section>

          <section v-if="invitations.data?.length" class="side-section stack-sm" aria-labelledby="h-invites">
            <h2 id="h-invites" class="h2">Invitations</h2>
            <ul class="plain-list">
              <li v-for="i in invitations.data" :key="i.id" class="member small">
                <span class="grow">{{ i.invitee?.login }} · {{ i.state.replace("_", " ") }} · <RelTime :at="i.created_at" /></span>
                <button v-if="i.state === 'pending'" type="button" class="link-button" :disabled="busy" @click="withdraw(i.id)">Withdraw</button>
              </li>
            </ul>
          </section>
        </aside>
        <aside v-else-if="c.kind === 'direct'" class="side stack-sm">
          <section class="side-section stack-sm" aria-labelledby="h-people">
            <h2 id="h-people" class="h2">People<span class="counter">{{ c.people?.length ?? 0 }}</span></h2>
            <ul class="plain-list">
              <li v-for="p in c.people ?? []" :key="p.login" class="member small">
                <RouterLink :to="`/${p.login}`" class="grow">{{ p.login }}</RouterLink>
              </li>
              <li v-for="i in c.invitations ?? []" :key="i.id" class="member small">
                <span class="grow secondary">{{ i.invitee.login }} · invited <RelTime :at="i.created_at" /></span>
                <button v-if="i.inviter?.login === session.user?.login" type="button" class="link-button" :disabled="busy" @click="withdrawDirect(i.id)">Withdraw</button>
              </li>
            </ul>
            <form v-if="c.viewer_can.write" class="row-actions" @submit.prevent="addDirect">
              <label for="cd-who" class="sr-only">Add by login</label>
              <input id="cd-who" v-model="directWho" class="input" maxlength="100" placeholder="login" />
              <button type="submit" class="btn btn-small" :disabled="busy || !directWho.trim()"><Icon name="person-add" />Add</button>
            </form>
            <p class="small secondary">Whoever you add reads what was said before. People whose settings don't let you add them at once get an invitation.</p>
          </section>
        </aside>
      </div>
    </template>
  </div>
</template>

<style scoped>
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

.h2 {
  margin: 0;
  font-size: var(--font-size-sm);
  font-weight: var(--font-weight-semibold);
}

.topic {
  margin: 0;
}

.layout {
  display: grid;
  grid-template-columns: minmax(0, 1fr) 18rem;
  gap: var(--space-4);
}

@media (max-width: 768px) {
  .layout {
    grid-template-columns: 1fr;
  }
}

.counter {
  margin-left: var(--space-2);
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.row-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

.plain-list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.member {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  padding: 2px 0;
}

.grow {
  flex: 1;
}
</style>
