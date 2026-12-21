<script setup lang="ts">
// An org: its repositories and teams. User profiles wait for GET /users/{login}.
import { computed } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import Avatar from "@/components/Avatar.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { plural } from "@/lib/format";
import { param, repoLink } from "@/lib/links";
import { call } from "@/lib/load";
import { usePaged } from "@/lib/paged";

const route = useRoute();
const org = computed(() => param(route.params.owner));
const tab = computed(() => (route.query.tab === "teams" ? "teams" : "repos"));

const repos = usePaged(org, (cursor) =>
  call(api.GET("/orgs/{org}/repos", { params: { path: { org: org.value }, query: { limit: 50, ...(cursor ? { cursor } : {}) } } })),
);
const teams = usePaged(org, (cursor) =>
  call(api.GET("/orgs/{org}/teams", { params: { path: { org: org.value }, query: { limit: 50, ...(cursor ? { cursor } : {}) } } })),
);
</script>

<template>
  <div class="owner">
    <div class="owner-header">
      <div class="container">
        <div class="title-row">
          <Avatar :name="org" :size="56" />
          <h1 class="title">{{ org }}</h1>
        </div>
        <nav class="tabs" aria-label="Organization">
          <RouterLink :to="{ query: {} }" class="tab" :class="{ active: tab === 'repos' }" :aria-current="tab === 'repos' ? 'page' : undefined">
            <Icon name="repo" />Repositories
          </RouterLink>
          <RouterLink :to="{ query: { tab: 'teams' } }" class="tab" :class="{ active: tab === 'teams' }" :aria-current="tab === 'teams' ? 'page' : undefined">
            <Icon name="people" />Teams
          </RouterLink>
        </nav>
      </div>
    </div>
    <div class="container page stack">
      <template v-if="tab === 'repos'">
        <ErrorState v-if="repos.error" :error="repos.error" />
        <Loading v-else-if="repos.loading" />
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
</style>
