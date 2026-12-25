<script setup lang="ts">
// An owner's projects, open or closed: an org's, or a user's. Each is
// listed only to those who can read it. Those who may make one here (an
// org's members, a user on their own page) get "New project".
import { computed, ref } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { param, projectLink, projectsLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { usePaged } from "@/lib/paged";
import { createOrgProject, createUserProject, ownerProjects, refusal } from "@/lib/projectCalls";
import { session } from "@/lib/session";

const route = useRoute();
const router = useRouter();
const owner = computed(() => param(route.params.owner));
const closed = computed(() => route.query.state === "closed");
const list = usePaged(
  () => `${owner.value}:${closed.value}`,
  (cursor) => ownerProjects(owner.value, closed.value ? "closed" : "open", cursor),
);
// Whether the owner is an org, and whether you may make a project there.
const org = useLoad(owner, () => call(api.GET("/orgs/{org}", { params: { path: { org: owner.value } } })).catch(() => null));
const mine = computed(() => !!session.user && session.user.login.toLowerCase() === owner.value.toLowerCase());
const canCreate = computed(() => (org.data ? org.data.viewer_permissions.includes("org.projects.create") : mine.value));

const making = ref(false);
const title = ref("");
const description = ref("");
const visible = ref(false);
const busy = ref(false);
const error = ref("");
async function create() {
  busy.value = true;
  error.value = "";
  const body = { title: title.value.trim(), short_description: description.value.trim(), public: visible.value };
  try {
    const j = org.data ? await createOrgProject(owner.value, body) : await createUserProject(body);
    void router.push(projectLink(j.owner.login, j.number));
  } catch (e) {
    error.value = refusal(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div class="container page stack">
    <div class="toolbar">
      <h1 class="h"><Icon name="project" />{{ owner }}'s projects</h1>
      <span class="spacer" />
      <RouterLink :to="`/${owner}`" class="btn btn-small">{{ org.data ? "The organization" : "The profile" }}</RouterLink>
      <button v-if="canCreate" type="button" class="btn btn-primary" :aria-expanded="making" @click="making = !making"><Icon name="plus" />New project</button>
    </div>
    <form v-if="making" class="box form" aria-labelledby="np-head" @submit.prevent="create">
      <h2 id="np-head" class="h-section">New project</h2>
      <div class="field">
        <label for="np-title">Title</label>
        <input id="np-title" v-model="title" class="input" maxlength="256" required autofocus />
      </div>
      <div class="field">
        <label for="np-desc">Short description <span class="muted">(optional)</span></label>
        <input id="np-desc" v-model="description" class="input" maxlength="256" />
      </div>
      <label class="choice">
        <input v-model="visible" type="checkbox" />
        <span>
          Public
          <span class="help small">Anyone may read the project. Its items still show only to those who can read their issues.</span>
        </span>
      </label>
      <p class="small muted">It starts with a Status field (Todo, In progress, Done), a board by Status and a table, and GitHub's workflows on.</p>
      <p v-if="error" class="text-danger small" role="alert">{{ error }}</p>
      <div class="form-actions">
        <button type="submit" class="btn btn-primary" :disabled="busy || !title.trim()">Make the project</button>
        <button type="button" class="btn" @click="making = false">Cancel</button>
      </div>
    </form>
    <section class="box" aria-label="Projects">
      <header class="box-header">
        <nav class="states" aria-label="State">
          <RouterLink :to="projectsLink(owner)" :class="{ on: !closed }" :aria-current="!closed ? 'page' : undefined"><Icon name="project" />Open</RouterLink>
          <RouterLink :to="projectsLink(owner, true)" :class="{ on: closed }" :aria-current="closed ? 'page' : undefined"><Icon name="check" />Closed</RouterLink>
        </nav>
      </header>
      <ErrorState v-if="list.error" :error="list.error" />
      <Loading v-else-if="list.loading" />
      <p v-else-if="!list.items.length" class="box-empty">{{ closed ? "No closed projects you can see." : "No open projects you can see." }}</p>
      <ul v-else class="list">
        <li v-for="j in list.items" :key="j.id" class="box-row project">
          <Icon name="project" class="muted" />
          <div class="main">
            <RouterLink :to="projectLink(j.owner.login, j.number)" class="title">{{ j.title }}</RouterLink>
            <span class="tag tag-outline small">{{ j.public ? "Public" : "Private" }}</span>
            <p v-if="j.short_description" class="secondary small desc">{{ j.short_description }}</p>
            <p class="muted small desc">
              #{{ j.number }} ·
              <template v-if="j.closed && j.closed_at">closed <RelTime :at="j.closed_at" /></template>
              <template v-else>updated <RelTime :at="j.updated_at" /></template>
            </p>
          </div>
        </li>
      </ul>
      <LoadMore v-if="list.next" :loading="list.loadingMore" @more="list.more" />
    </section>
  </div>
</template>

<style scoped>
.h {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  margin: 0;
  font-size: var(--font-size-lg, 1.25rem);
}

.states {
  display: flex;
  gap: var(--space-4);
}

.states a {
  display: inline-flex;
  align-items: center;
  gap: var(--space-1);
  color: var(--color-text-secondary);
  text-decoration: none;
}

.states a.on {
  color: var(--color-text-strong);
  font-weight: var(--font-weight-semibold);
}

.list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.project {
  align-items: flex-start;
}

.main {
  flex: 1;
  min-width: 0;
}

.title {
  margin-right: var(--space-2);
  color: var(--color-text-strong);
  font-weight: var(--font-weight-semibold);
}

.desc {
  margin: 2px 0 0;
}
</style>
