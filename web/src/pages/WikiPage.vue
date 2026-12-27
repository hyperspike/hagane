<script setup lang="ts">
// The repo's wiki (D8): a page, its editor (?edit) and its versions
// (?history), with the wiki's pages beside it. No page named is Home.
import { computed, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import MarkdownInput from "@/components/MarkdownInput.vue";
import RelTime from "@/components/RelTime.vue";
import SafeHtml from "@/components/SafeHtml.vue";
import { ApiError, call, useLoad } from "@/lib/load";
import { param } from "@/lib/links";
import { failure } from "@/lib/mutate";
import { useRepo } from "@/lib/repo";

const route = useRoute();
const router = useRouter();
const { ref: repoRef, repo } = useRepo();
const name = computed(() => param(route.params.page) || "Home");
const editing = computed(() => route.query.edit !== undefined);
const history = computed(() => route.query.history !== undefined);
const canWrite = computed(() => !!repo.data?.viewer_permissions?.includes("repo.branches.write") && !repo.data?.archived);
const where = (page: string, query: Record<string, string> = {}) => ({ name: "wiki", params: { owner: repoRef.value.owner, repo: repoRef.value.repo, page: page.split("/") }, query });

const reloads = ref(0);
const pages = useLoad(
  () => [repoRef.value, reloads.value],
  () => call(api.GET("/repos/{owner}/{repo}/wiki/pages", { params: { path: repoRef.value } })),
);
const page = useLoad(
  () => [repoRef.value, name.value, reloads.value],
  async () => {
    try {
      return await call(api.GET("/repos/{owner}/{repo}/wiki/page", { params: { path: repoRef.value, query: { name: name.value } } }));
    } catch (e) {
      if (e instanceof ApiError && e.status === 404 && e.problem?.code !== "wiki_disabled") return null; // not written yet
      throw e;
    }
  },
);
const versions = useLoad(
  () => (history.value ? [repoRef.value, name.value, reloads.value] : null),
  () => call(api.GET("/repos/{owner}/{repo}/wiki/history", { params: { path: repoRef.value, query: { name: name.value } } })),
);

const draft = ref("");
const message = ref("");
const busy = ref(false);
const error = ref("");
watch(
  [editing, () => page.data],
  ([e, p]) => {
    if (e) {
      draft.value = p?.body ?? "";
      message.value = "";
      error.value = "";
    }
  },
  { immediate: true },
);

async function save() {
  busy.value = true;
  error.value = "";
  try {
    await call(
      api.PUT("/repos/{owner}/{repo}/wiki/page", {
        params: { path: repoRef.value, query: { name: name.value } },
        body: { body: draft.value, ...(message.value.trim() ? { message: message.value.trim() } : {}), ...(page.data ? { expected_commit_id: page.data.commit_id } : {}) },
      }),
    );
    reloads.value++;
    await router.push(where(name.value));
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}

async function remove() {
  busy.value = true;
  error.value = "";
  try {
    await call(api.DELETE("/repos/{owner}/{repo}/wiki/page", { params: { path: repoRef.value, query: { name: name.value } } }));
    reloads.value++;
    await router.push(where("Home"));
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}

const newName = ref("");
async function create() {
  const n = newName.value.trim().replace(/\s+/g, "-");
  if (!n) return;
  newName.value = "";
  await router.push(where(n, { edit: "" }));
}
const cloneURL = computed(() => (repo.data?.clone_url ? repo.data.clone_url.replace(/\.git$/, ".wiki.git") : ""));
</script>

<template>
  <div class="container page wiki">
    <ErrorState v-if="pages.error" :error="pages.error" />
    <template v-else>
      <main class="main stack">
        <header class="head">
          <h1 class="h1">{{ page.data?.title ?? name.split("/").pop()!.replace(/-/g, " ") }}</h1>
          <span class="spacer" />
          <template v-if="!editing">
            <RouterLink v-if="page.data" :to="where(name, history ? {} : { history: '' })" class="btn btn-small">
              <Icon name="history" />{{ history ? "Page" : "History" }}
            </RouterLink>
            <RouterLink v-if="canWrite" :to="where(name, { edit: '' })" class="btn btn-small"><Icon name="pencil" />{{ page.data ? "Edit" : "Create" }}</RouterLink>
          </template>
        </header>
        <ErrorState v-if="page.error" :error="page.error" />
        <Loading v-else-if="page.loading && page.data === undefined" />
        <form v-else-if="editing && canWrite" class="stack" @submit.prevent="save">
          <label class="sr-only" for="wiki-body">Page text, in Markdown</label>
          <MarkdownInput id="wiki-body" v-model="draft" rows="20" />
          <label class="field-label" for="wiki-message">What changed <span class="muted">(optional)</span></label>
          <input id="wiki-message" v-model="message" class="input" maxlength="1000" :placeholder="`${page.data ? 'Update' : 'Create'} ${name}`" />
          <div class="form-actions">
            <button type="submit" class="btn btn-primary" :disabled="busy">{{ busy ? "Saving…" : "Save page" }}</button>
            <RouterLink :to="where(name)" class="btn">Cancel</RouterLink>
            <span class="spacer" />
            <button v-if="page.data" type="button" class="btn btn-danger" :disabled="busy" @click="remove">Delete page</button>
          </div>
          <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
        </form>
        <section v-else-if="history" class="box" aria-label="Versions">
          <ErrorState v-if="versions.error" :error="versions.error" />
          <Loading v-else-if="!versions.data" />
          <ul v-else class="list">
            <li v-for="c in versions.data.items" :key="c.id" class="box-row version">
              <span class="strong">{{ c.subject }}</span>
              <span class="small secondary">{{ c.author.name }}, <RelTime :at="c.author.date" /></span>
              <span class="spacer" />
              <span class="mono small muted">{{ c.id.slice(0, 7) }}</span>
            </li>
          </ul>
        </section>
        <SafeHtml v-else-if="page.data" :html="page.data.html" class="markdown-body box box-body" />
        <p v-else class="box box-body muted">
          There's no page {{ name }} yet.<template v-if="canWrite"> <RouterLink :to="where(name, { edit: '' })">Write it</RouterLink>.</template>
        </p>
      </main>
      <aside class="side stack" aria-label="Pages">
        <section class="box">
          <header class="box-header"><h2 class="h-section">Pages</h2></header>
          <Loading v-if="!pages.data" />
          <p v-else-if="!pages.data.items.length" class="box-body muted small">None yet.</p>
          <ul v-else class="list">
            <li v-for="p in pages.data.items" :key="p.name" class="box-row">
              <RouterLink :to="where(p.name)" :aria-current="p.name === name ? 'page' : undefined">{{ p.name.replace(/-/g, " ") }}</RouterLink>
            </li>
          </ul>
          <p v-if="pages.data?.truncated" class="box-body small muted">Only the first 1,000 are listed.</p>
          <form v-if="canWrite" class="box-body new" @submit.prevent="create">
            <label class="sr-only" for="wiki-new">New page's name</label>
            <input id="wiki-new" v-model="newName" class="input input-small" placeholder="New page" maxlength="255" />
            <button type="submit" class="btn btn-small" :disabled="!newName.trim()"><Icon name="plus" />Add</button>
          </form>
        </section>
        <p v-if="cloneURL" class="small secondary">Clone it: <code class="mono">{{ cloneURL }}</code></p>
      </aside>
    </template>
  </div>
</template>

<style scoped>
.wiki {
  display: grid;
  grid-template-columns: minmax(0, 1fr) 16rem;
  gap: var(--space-6);
  align-items: start;
}

.head {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.version {
  display: flex;
  align-items: baseline;
  gap: var(--space-2);
}

.new {
  display: flex;
  gap: var(--space-2);
}

.side code {
  overflow-wrap: anywhere;
}

@media (max-width: 767.98px) {
  .wiki {
    grid-template-columns: 1fr;
  }
}
</style>
