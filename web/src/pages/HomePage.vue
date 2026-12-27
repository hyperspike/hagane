<script setup lang="ts">
// Signed in: your organizations, a new repository if you may make one, and
// what happened in your orgs and your own repos.
// For everyone: go to an org or repo by name.
import { computed, ref } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import ActivityFeed, { type FeedQuery } from "@/components/ActivityFeed.vue";
import Avatar from "@/components/Avatar.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { call, useLoad } from "@/lib/load";
import { myOrgs } from "@/lib/orgs";
import { session } from "@/lib/session";

const orgs = useLoad(
  () => session.user?.login ?? "",
  () => (session.user ? myOrgs() : Promise.resolve([])),
);
const following = ref(false);
const activity = (query: FeedQuery) => call(api.GET("/user/activity", { params: { query: { ...query, ...(following.value ? { following: true } : {}) } } }));
const canCreate = computed(() => !!orgs.data?.some((o) => o.viewer_permissions.includes("org.repos.create")));

const router = useRouter();
const target = ref("");

function go() {
  const parts = target.value.trim().replace(/^\/+|\/+$/g, "").split("/").filter(Boolean);
  if (parts.length === 1) void router.push({ name: "owner", params: { owner: parts[0]! } });
  else if (parts.length === 2) void router.push({ name: "repo", params: { owner: parts[0]!, repo: parts[1]! } });
}
</script>

<template>
  <div class="container page home">
    <h1 class="h">Hagane</h1>
    <form class="go" role="search" @submit.prevent="go">
      <label for="go-input" class="secondary">Go to an organization or repository</label>
      <div class="row">
        <input id="go-input" v-model="target" class="input field" type="text" placeholder="org or org/repo" autocomplete="off" spellcheck="false" />
        <button type="submit" class="btn btn-primary"><Icon name="arrow-left" class="flip" />Go</button>
      </div>
    </form>
    <section v-if="session.user" class="box orgs" aria-labelledby="orgs-h">
      <header class="box-header">
        <h2 id="orgs-h" class="h2">Your organizations</h2>
        <span class="spacer" />
        <span class="field-row">
          <RouterLink v-if="session.user?.enterprise_permissions.includes('enterprise.orgs.create')" :to="{ name: 'new-org' }" class="btn btn-small"><Icon name="organization" />New organization</RouterLink>
          <RouterLink v-if="canCreate" :to="{ name: 'new-repo' }" class="btn btn-small btn-primary"><Icon name="plus" />New repository</RouterLink>
        </span>
      </header>
      <ErrorState v-if="orgs.error" :error="orgs.error" />
      <Loading v-else-if="orgs.loading" />
      <p v-else-if="!orgs.data?.length" class="box-row muted">You aren't a member of any organization.</p>
      <ul v-else class="list">
        <li v-for="o in orgs.data" :key="o.id" class="box-row">
          <Avatar :name="o.login" :src="o.avatar_url" :size="24" />
          <RouterLink :to="{ name: 'owner', params: { owner: o.login } }" class="name">{{ o.login }}</RouterLink>
          <span v-if="o.name && o.name !== o.login" class="muted ellipsis">{{ o.name }}</span>
        </li>
      </ul>
    </section>
    <section v-if="session.user" class="feed" aria-labelledby="feed-h">
      <header class="feed-h">
        <h2 id="feed-h" class="h2">Activity</h2>
        <span class="btn-group" role="group" aria-label="Whose activity">
          <button type="button" class="btn btn-small" :aria-pressed="!following" @click="following = false">Your organizations</button>
          <button type="button" class="btn btn-small" :aria-pressed="following" @click="following = true">Following</button>
        </span>
      </header>
      <ActivityFeed
        :source="`${following ? 'following' : 'me'}:${session.user.login}`"
        :load="activity"
        :label="following ? 'Activity of the people you follow' : 'Activity in your organizations and repositories'"
        :empty="following ? 'Nobody you follow has done anything you can see yet. Follow people from their profiles.' : 'Nothing has happened in your organizations or repositories yet.'"
      />
    </section>
  </div>
</template>

<style scoped>
.home {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: var(--space-6);
  padding-top: 15vh;
}

.h {
  font-size: var(--font-size-h1);
  line-height: var(--line-height-h1);
}

.go {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  width: min(440px, 100%);
}

.field {
  flex: 1;
}

.row {
  flex-wrap: nowrap;
}

.orgs,
.feed {
  width: min(640px, 100%);
}

.feed-h {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-3);
}

.feed-h .btn[aria-pressed="true"] {
  border-color: var(--color-accent-border);
  background: var(--color-surface-box-header);
  font-weight: var(--font-weight-semibold);
}

.feed {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.h2 {
  font-size: var(--font-size-base);
  font-weight: var(--font-weight-medium);
}

.spacer {
  flex: 1;
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
  background: var(--color-surface-page);
  border-radius: 0 0 var(--radius-default) var(--radius-default);
}

.name {
  font-weight: var(--font-weight-medium);
}

.flip {
  transform: scaleX(-1);
}
</style>
