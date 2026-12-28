<script setup lang="ts">
// A user's, bot's or agent's profile (getUser): only those signed in to the
// same enterprise see one; anyone else gets the same 404 as for no one. A
// user's lists their personal repositories the viewer can see, and every
// profile what its owner did that the viewer may read.
import { computed, ref } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import { failure } from "@/lib/mutate";
import { call, useLoad } from "@/lib/load";
import { usePaged } from "@/lib/paged";
import { projectsLink } from "@/lib/links";
import { withAvatar } from "@/lib/avatars";
import { session } from "@/lib/session";
import ActivityFeed, { type FeedQuery } from "./ActivityFeed.vue";
import Avatar from "./Avatar.vue";
import AvatarEditor from "./AvatarEditor.vue";
import ErrorState from "./ErrorState.vue";
import Loading from "./Loading.vue";
import Icon from "./Icon.vue";
import RelTime from "./RelTime.vue";
import RepoList from "./RepoList.vue";
import ReportButton from "./moderation/ReportButton.vue";

const props = defineProps<{ login: string }>();
const user = useLoad(
  () => props.login,
  () => call(api.GET("/users/{login}", { params: { path: { login: props.login } } })),
);
const mine = computed(() => !!user.data && session.user?.login === user.data.login);
function changed(url: string | undefined) {
  if (user.data) user.data = withAvatar(user.data, url);
  if (session.user && mine.value) session.user = withAvatar(session.user, url);
}
// Only users have repositories of their own.
const isUser = computed(() => user.data?.kind === "user");
const repos = usePaged(
  () => (isUser.value ? props.login : ""),
  (cursor) =>
    isUser.value
      ? call(api.GET("/users/{login}/repos", { params: { path: { login: props.login }, query: { limit: 50, ...(cursor ? { cursor } : {}) } } }))
      : Promise.resolve({ items: [] }),
);
const activity = (query: FeedQuery) => call(api.GET("/users/{login}/activity", { params: { path: { login: props.login }, query } }));
const kind = computed(() => ({ user: "", bot: "Bot", agent: "Agent" })[user.data?.kind ?? "user"]);

// Messaging and blocking another person (chat, CH3): only people take
// part in direct conversations. Whether you blocked them is in your own
// list; whether they blocked you is never shown.
const router = useRouter();
const reachable = computed(() => !!user.data && isUser.value && !mine.value && session.user?.kind === "user");
const blocked = ref(false);
const chat = ref({ busy: false, error: "" });
useLoad(
  () => (reachable.value ? props.login : ""),
  async () => {
    if (!reachable.value) return null;
    const b = await call(api.GET("/user/blocks"));
    blocked.value = b.items.some((x) => x.user.login.toLowerCase() === props.login.toLowerCase());
    return b;
  },
);
async function chatAct(f: () => Promise<unknown>) {
  chat.value = { busy: true, error: "" };
  try {
    await f();
  } catch (e) {
    chat.value.error = failure(e);
  } finally {
    chat.value.busy = false;
  }
}
// Following (D6): their activity in your dashboard's Following feed.
const following = ref(false);
useLoad(
  () => (reachable.value ? `follow:${props.login}` : ""),
  async () => {
    if (!reachable.value) return null;
    const r = await api.GET("/user/following/{login}", { params: { path: { login: props.login } } });
    following.value = r.response.status === 204;
    return following.value;
  },
);
const follow = (on: boolean) =>
  chatAct(async () => {
    const p = { params: { path: { login: props.login } } };
    await call(on ? api.PUT("/user/following/{login}", p) : api.DELETE("/user/following/{login}", p));
    following.value = on;
  });
const message = () =>
  chatAct(async () => {
    const c = await call(api.POST("/user/conversations", { body: { people: [props.login] } }));
    await router.push({ name: "chat-conversation", params: { id: c.id } });
  });
const block = (on: boolean) =>
  chatAct(async () => {
    const p = { params: { path: { login: props.login } } };
    await call(on ? api.PUT("/user/blocks/{login}", p) : api.DELETE("/user/blocks/{login}", p));
    blocked.value = on;
  });
</script>

<template>
  <div class="container page stack">
    <ErrorState v-if="user.error" :error="user.error" />
    <Loading v-else-if="!user.data" />
    <section v-else class="profile" :aria-label="`Profile of ${user.data.login}`">
      <Avatar :name="user.data.login" :src="user.data.avatar_url" :size="96" :square="user.data.kind !== 'user'" />
      <div class="stack-tight">
        <h1 class="name">
          {{ user.data.display_name || user.data.login }}
          <span v-if="kind" class="tag tag-outline">{{ kind }}</span>
        </h1>
        <p v-if="user.data.display_name" class="login secondary">{{ user.data.login }}</p>
        <p v-if="user.data.on_behalf_of" class="secondary">
          Acts for <RouterLink :to="`/${user.data.on_behalf_of}`">{{ user.data.on_behalf_of }}</RouterLink>
        </p>
        <p class="muted small">Joined <RelTime :at="user.data.created_at" /></p>
        <AvatarEditor v-if="mine" :target="{ kind: 'user' }" :has="!!user.data.avatar_url" @changed="changed" />
        <div v-if="reachable" class="chat-actions">
          <button type="button" class="btn btn-small" :disabled="chat.busy" :aria-pressed="following" @click="follow(!following)"><Icon name="person" />{{ following ? "Unfollow" : "Follow" }}</button>
          <button v-if="!blocked" type="button" class="btn btn-small" :disabled="chat.busy" @click="message"><Icon name="comment-discussion" />Message</button>
          <button v-if="!blocked" type="button" class="btn btn-small" :disabled="chat.busy" @click="block(true)"><Icon name="blocked" />Block</button>
          <button v-else type="button" class="btn btn-small" :disabled="chat.busy" @click="block(false)">Unblock</button>
          <ReportButton :target="{ kind: 'user', login: user.data.login }" :noun="user.data.login" align="left" />
          <span v-if="chat.error" class="small text-danger" role="alert">{{ chat.error }}</span>
        </div>
      </div>
    </section>
    <section v-if="isUser" class="stack" aria-labelledby="pr-repos">
      <div class="repos-head">
        <h2 id="pr-repos" class="h">Repositories</h2>
        <RouterLink :to="projectsLink(user.data!.login)" class="small projects-link"><Icon name="project" />Projects</RouterLink>
        <span v-if="mine" class="repos-actions">
          <RouterLink :to="{ name: 'user-deleted' }" class="small">Deleted repositories</RouterLink>
          <RouterLink :to="{ name: 'new-repo', query: { org: user.data!.login } }" class="btn btn-primary btn-small"> <Icon name="plus" />New repository </RouterLink>
        </span>
      </div>
      <RepoList :repos="repos" :empty="mine ? 'You have no repositories of your own yet.' : `${user.data!.login} has no repositories of their own you can see.`" />
    </section>
    <section v-if="user.data" class="stack" aria-labelledby="pr-activity">
      <h2 id="pr-activity" class="h activity-head">Activity</h2>
      <ActivityFeed
        :source="`user:${login}`"
        :load="activity"
        :label="`Activity of ${user.data.login}`"
        :empty="mine ? 'You haven\'t done anything others can see yet.' : `Nothing ${user.data.login} did is visible to you yet.`"
      />
    </section>
  </div>
</template>

<style scoped>
.profile {
  display: flex;
  align-items: center;
  gap: var(--space-4);
  padding-top: var(--space-4);
}

.stack-tight {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
}

.name {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  font-size: var(--font-size-h2);
  line-height: var(--line-height-h2);
}

.login {
  font-size: var(--font-size-lg);
}

.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.chat-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

.repos-actions {
  display: inline-flex;
  align-items: center;
  gap: var(--space-3);
}

.activity-head {
  padding-top: var(--space-4);
}

.projects-link {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  margin-right: auto;
}

.repos-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-2);
  padding-top: var(--space-4);
}
</style>
