<script setup lang="ts">
// An org: its repositories, and its teams for those who may see them. A
// login that is no org's is a user's: their profile.
import { computed } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import Avatar from "@/components/Avatar.vue";
import AvatarEditor from "@/components/AvatarEditor.vue";
import { withAvatar } from "@/lib/avatars";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import ProfileView from "@/components/ProfileView.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { plural } from "@/lib/format";
import { orgSettingsLink, param, repoLink } from "@/lib/links";
import { ORG_SETTINGS_PERMS } from "@/lib/org";
import { call, useLoad } from "@/lib/load";
import { usePaged } from "@/lib/paged";

const route = useRoute();
const org = computed(() => param(route.params.owner));
const info = useLoad(org, () => call(api.GET("/orgs/{org}", { params: { path: { org: org.value } } })));
const canProfile = computed(() => !!info.data?.viewer_permissions.includes("org.profile.write"));
function changed(url: string | undefined) {
  if (info.data) info.data = withAvatar(info.data, url);
}
const canSettings = computed(() => ORG_SETTINGS_PERMS.some((p) => info.data?.viewer_permissions.includes(p)));
const canCreate = computed(() => !!info.data?.viewer_permissions.includes("org.repos.create"));
const canTeams = computed(() => !!info.data?.viewer_permissions.includes("org.teams.read"));
const tab = computed(() => (route.query.tab === "teams" && canTeams.value ? "teams" : "repos"));

const isUser = computed(() => info.error?.status === 404);
// Repos load once the org is known to exist, so a user's page asks for none.
const repos = usePaged(
  () => (info.data?.login === org.value ? org.value : ""),
  (cursor) =>
    info.data?.login === org.value
      ? call(api.GET("/orgs/{org}/repos", { params: { path: { org: org.value }, query: { limit: 50, ...(cursor ? { cursor } : {}) } } }))
      : Promise.resolve({ items: [] }),
);
// Repositories offered to the org, for those who may accept them: a
// prompt, since an offered repository can't be pushed to until decided.
const canRespond = computed(() => !!info.data?.viewer_permissions.includes("org.transfers.respond"));
const offers = useLoad(
  () => [org.value, canRespond.value],
  () =>
    canRespond.value
      ? call(api.GET("/orgs/{org}/transfers", { params: { path: { org: org.value }, query: { limit: 100 } } })).catch(() => ({ items: [] }))
      : Promise.resolve({ items: [] }),
);
const offered = computed(() => (offers.data?.items ?? []).filter((t) => t.state === "pending"));
// Teams load only when shown: most callers may not list them.
const teams = usePaged(
  () => (tab.value === "teams" ? org.value : ""),
  (cursor) =>
    tab.value === "teams"
      ? call(api.GET("/orgs/{org}/teams", { params: { path: { org: org.value }, query: { limit: 50, ...(cursor ? { cursor } : {}) } } }))
      : Promise.resolve({ items: [] }),
);
</script>

<template>
  <ProfileView v-if="isUser" :login="org" />
  <div v-else-if="info.error" class="container page"><ErrorState :error="info.error" /></div>
  <div v-else class="owner">
    <div class="owner-header">
      <div class="container">
        <div class="title-row">
          <Avatar :name="org" :src="info.data?.avatar_url" :size="56" />
          <h1 class="title">
            {{ info.data?.name || org }}
            <span v-if="info.data?.name && info.data.name !== info.data.login" class="login muted">{{ info.data.login }}</span>
          </h1>
          <span class="new field-row">
            <RouterLink v-if="canSettings" :to="orgSettingsLink(org)" class="btn btn-small"><Icon name="gear" />Settings</RouterLink>
            <RouterLink v-if="canCreate" :to="{ name: 'new-repo', query: { org } }" class="btn btn-primary btn-small"><Icon name="plus" />New repository</RouterLink>
          </span>
          <AvatarEditor v-if="canProfile" class="edit" :target="{ kind: 'org', org }" :has="!!info.data?.avatar_url" @changed="changed" />
        </div>
        <nav class="tabs" aria-label="Organization">
          <RouterLink :to="{ query: {} }" class="tab" :class="{ active: tab === 'repos' }" :aria-current="tab === 'repos' ? 'page' : undefined">
            <Icon name="repo" />Repositories
          </RouterLink>
          <RouterLink v-if="canTeams" :to="{ query: { tab: 'teams' } }" class="tab" :class="{ active: tab === 'teams' }" :aria-current="tab === 'teams' ? 'page' : undefined">
            <Icon name="people" />Teams
          </RouterLink>
        </nav>
      </div>
    </div>
    <div class="container page stack">
      <p v-if="offered.length" class="box box-row offers small" role="status">
        <Icon name="repo" />
        <span v-if="offered.length === 1">
          <strong>{{ offered[0]!.from.login }}/{{ offered[0]!.name }}</strong> is offered to {{ org }}, waiting for you to accept it.
        </span>
        <span v-else>{{ offered.length }} repositories are offered to {{ org }}, waiting for you to accept them.</span>
        <span class="spacer" />
        <RouterLink :to="orgSettingsLink(org, 'transfers')" class="btn btn-small">Review</RouterLink>
      </p>
      <template v-if="tab === 'repos'">
        <ErrorState v-if="repos.error" :error="repos.error" />
        <Loading v-else-if="repos.loading || !info.data" />
        <p v-else-if="repos.items.length === 0" class="box box-empty">This organization has no repositories you can see.</p>
        <ul v-else class="box list">
          <li v-for="r in repos.items" :key="r.id" class="item">
            <div class="row">
              <Icon :name="r.visibility === 'private' ? 'lock' : 'repo'" class="secondary" />
              <RouterLink :to="repoLink({ owner: r.owner.login, repo: r.name })" class="repo-name">{{ r.name }}</RouterLink>
              <span v-if="r.visibility !== 'public'" class="tag tag-outline">{{ r.visibility === "private" ? "Private" : "Internal" }}</span>
              <span v-if="r.archived" class="tag tag-outline">Archived</span>
            </div>
            <p v-if="r.description" class="secondary">{{ r.description }}</p>
            <div v-if="r.topics?.length" class="row">
              <span v-for="t in r.topics" :key="t" class="tag">{{ t }}</span>
            </div>
            <p class="muted small">Updated <RelTime :at="r.updated_at" /></p>
          </li>
          <LoadMore v-if="repos.next" :loading="repos.loadingMore" @more="repos.more" />
        </ul>
      </template>
      <template v-else>
        <ErrorState v-if="teams.error" :error="teams.error" />
        <Loading v-else-if="teams.loading" />
        <p v-else-if="teams.items.length === 0" class="box box-empty">This organization has no teams you can see.</p>
        <ul v-else class="box list">
          <li v-for="t in teams.items" :key="t.id" class="item">
            <div class="row">
              <Icon name="people" class="secondary" />
              <span class="repo-name">{{ t.name }}</span>
              <span class="muted small">{{ plural(t.members_count, "member") }}</span>
              <span v-if="t.idp_group" class="tag tag-outline">Synced from IdP</span>
            </div>
            <p v-if="t.description" class="secondary">{{ t.description }}</p>
          </li>
          <LoadMore v-if="teams.next" :loading="teams.loadingMore" @more="teams.more" />
        </ul>
      </template>
    </div>
  </div>
</template>

<style scoped>
.offers {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--space-2);
  margin: 0;
  border-color: var(--color-accent-border);
}

.offers > span:not(.spacer) {
  flex: 1 1 0;
  min-width: 0;
}

.offers > svg {
  flex: none;
}

.owner-header {
  border-bottom: var(--border-width) solid var(--color-border-default);
}

.title-row {
  display: flex;
  align-items: center;
  gap: var(--space-3);
  padding-top: var(--space-4);
  padding-bottom: var(--space-2);
}

.new {
  margin-left: auto;
}

.new + .edit {
  margin-left: 0;
}

.edit {
  margin-left: auto;
}

.title {
  font-size: var(--font-size-h2);
  line-height: var(--line-height-h2);
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
  background: var(--color-surface-page);
}

.item {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: var(--space-3) var(--space-4);
  border-top: var(--border-width) solid var(--color-border-default);
}

.item:first-child {
  border-top: 0;
}

.repo-name {
  font-size: var(--font-size-lg);
  font-weight: var(--font-weight-semibold);
}
.login {
  font-size: var(--font-size-lg);
  font-weight: var(--font-weight-regular);
  margin-left: var(--space-2);
}
</style>
