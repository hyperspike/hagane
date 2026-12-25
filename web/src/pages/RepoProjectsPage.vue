<script setup lang="ts">
// A repo's Projects tab (PL8): the projects of the repo's owner linked to
// it, open or closed, each listed only to those who read it. Those who
// change the repo's settings link one they administer, or make a new one,
// which is linked as it is made. Adding an issue to a project doesn't link
// its repo: linking is done here, or in the project's settings.
import { computed, ref } from "vue";
import { useRoute, useRouter } from "vue-router";
import type { Project } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { projectLink, projectsLink } from "@/lib/links";
import { useLoad } from "@/lib/load";
import { usePaged } from "@/lib/paged";
import { createOrgProject, createUserProject, linkRepo, may, ownerProjects, refusal, repoProjects, unlinkFromRepo } from "@/lib/projectCalls";
import { useRepo } from "@/lib/repo";
import { session } from "@/lib/session";

const route = useRoute();
const router = useRouter();
const { ref: at, repo } = useRepo();
const closed = computed(() => route.query.state === "closed");
// Read again after a link or an unlink.
const tick = ref(0);
const list = usePaged(
  () => `${at.value.owner}/${at.value.repo}:${closed.value}:${tick.value}`,
  (cursor) => repoProjects(at.value, closed.value ? "closed" : "open", cursor),
);
const stateLink = (c: boolean) => ({ name: "repo-projects", params: { owner: at.value.owner, repo: at.value.repo }, query: c ? { state: "closed" } : {} });

// Linking takes repo.settings.write here and project.admin there;
// unlinking, either alone, so this repo's admins take any project off it.
const canLink = computed(() => !!repo.data?.viewer_permissions?.includes("repo.settings.write"));
const personal = computed(() => repo.data?.owner.kind === "user");
// A user's repo gets projects of the user's own; an org's, the org's.
const canCreate = computed(() => canLink.value && (!personal.value || session.user?.login.toLowerCase() === at.value.owner.toLowerCase()));

const busy = ref(false);
const error = ref("");
const status = ref("");
async function act(f: () => Promise<void>, ok: string) {
  busy.value = true;
  error.value = "";
  status.value = "";
  try {
    await f();
    status.value = ok;
  } catch (e) {
    error.value = refusal(e);
  } finally {
    busy.value = false;
  }
}

// The owner's open projects you administer that aren't linked yet.
const linking = ref(false);
const candidates = useLoad(
  () => (linking.value ? `${at.value.owner}:${list.items.length}` : ""),
  async (): Promise<Project[]> => {
    if (!linking.value) return [];
    const out: Project[] = [];
    let cursor: string | undefined;
    for (let page = 0; page < 5; page++) {
      const p = await ownerProjects(at.value.owner, "open", cursor);
      out.push(...p.items.filter((j) => may(j, "project.admin")));
      if (!p.next_cursor) break;
      cursor = p.next_cursor;
    }
    const linked = new Set(list.items.map((j) => j.id));
    return out.filter((j) => !linked.has(j.id));
  },
);
const pick = ref("");
async function link() {
  const j = candidates.data?.find((x) => x.id === pick.value);
  if (!j) return;
  await act(async () => {
    await linkRepo({ owner: j.owner.login, project_number: j.number }, at.value.repo);
    linking.value = false;
    pick.value = "";
    tick.value++;
  }, `Linked ${j.title}.`);
}
async function unlink(j: Project) {
  await act(async () => {
    await unlinkFromRepo(at.value, j.number);
    tick.value++;
  }, `Unlinked ${j.title}.`);
}

const making = ref(false);
const title = ref("");
const visible = ref(false);
async function create() {
  await act(async () => {
    const body = { title: title.value.trim(), public: visible.value, repository: at.value.repo };
    const j = personal.value ? await createUserProject(body) : await createOrgProject(at.value.owner, body);
    void router.push(projectLink(j.owner.login, j.number));
  }, "Made.");
}
</script>

<template>
  <div class="container page stack">
    <div class="toolbar">
      <h2 class="h"><Icon name="project" />Projects</h2>
      <span class="spacer" />
      <RouterLink :to="projectsLink(at.owner)" class="btn btn-small">All of {{ at.owner }}'s projects</RouterLink>
      <button v-if="canLink" type="button" class="btn" :aria-expanded="linking" @click="linking = !linking"><Icon name="link" />Link a project</button>
      <button v-if="canCreate" type="button" class="btn btn-primary" :aria-expanded="making" @click="making = !making"><Icon name="plus" />New project</button>
    </div>
    <p v-if="error" class="text-danger small" role="alert">{{ error }}</p>
    <p class="sr-only" role="status" aria-live="polite">{{ status }}</p>

    <form v-if="linking" class="box form" aria-labelledby="lp-head" @submit.prevent="link">
      <h3 id="lp-head" class="h-section">Link a project</h3>
      <p class="small muted">A project of {{ at.owner }}'s that you administer. It then shows here, to those who can read it.</p>
      <Loading v-if="candidates.loading" />
      <ErrorState v-else-if="candidates.error" :error="candidates.error" />
      <p v-else-if="!candidates.data?.length" class="small muted">No open project of {{ at.owner }}'s that you administer is left to link.</p>
      <div v-else class="field-row">
        <label for="lp-pick" class="sr-only">Project</label>
        <select id="lp-pick" v-model="pick" class="input">
          <option value="" disabled>Choose a project</option>
          <option v-for="j in candidates.data" :key="j.id" :value="j.id">#{{ j.number }} {{ j.title }}</option>
        </select>
        <button type="submit" class="btn btn-primary" :disabled="busy || !pick">Link</button>
        <button type="button" class="btn" @click="linking = false">Cancel</button>
      </div>
    </form>

    <form v-if="making" class="box form" aria-labelledby="rp-head" @submit.prevent="create">
      <h3 id="rp-head" class="h-section">New project</h3>
      <div class="field">
        <label for="rp-title">Title</label>
        <input id="rp-title" v-model="title" class="input" maxlength="256" required autofocus />
      </div>
      <label class="choice">
        <input v-model="visible" type="checkbox" />
        <span>Public <span class="help small">Anyone may read the project. Its items still show only to those who can read their issues.</span></span>
      </label>
      <p class="small muted">{{ personal ? "Yours" : `${at.owner}'s` }}, linked to {{ at.repo }}, with a board by Status, a table, and GitHub's workflows on.</p>
      <div class="form-actions">
        <button type="submit" class="btn btn-primary" :disabled="busy || !title.trim()">Make the project</button>
        <button type="button" class="btn" @click="making = false">Cancel</button>
      </div>
    </form>

    <section class="box" aria-label="Linked projects">
      <header class="box-header">
        <nav class="states" aria-label="State">
          <RouterLink :to="stateLink(false)" :class="{ on: !closed }" :aria-current="!closed ? 'page' : undefined"><Icon name="project" />Open</RouterLink>
          <RouterLink :to="stateLink(true)" :class="{ on: closed }" :aria-current="closed ? 'page' : undefined"><Icon name="check" />Closed</RouterLink>
        </nav>
      </header>
      <ErrorState v-if="list.error" :error="list.error" />
      <Loading v-else-if="list.loading" />
      <p v-else-if="!list.items.length" class="box-empty">
        {{ closed ? "No closed projects linked here that you can see." : "No open projects linked here that you can see." }}
      </p>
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
          <button v-if="canLink" type="button" class="btn btn-small" :disabled="busy" @click="unlink(j)">Unlink</button>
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
  font-size: var(--font-size-h);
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
