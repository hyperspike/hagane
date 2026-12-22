<script setup lang="ts">
// The repo's Actions cache: entries jobs saved with actions/cache, newest
// first, to look through by key and to delete, one or every entry with a
// key (how a poisoned entry is purged). Isolated entries, saved by fork
// pull requests' and agents' runs, are never restored by a trusted run.
import { computed, ref } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import type { ActionsCache } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { refWords } from "@/lib/actions";
import { bytes, plural } from "@/lib/format";
import { actionsLink, pullLink, treeLink } from "@/lib/links";
import { call } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { usePaged } from "@/lib/paged";
import { useRepo } from "@/lib/repo";

const route = useRoute();
const router = useRouter();
const { ref: repoRef, repo } = useRepo();
const key = computed(() => (typeof route.query.key === "string" ? route.query.key : ""));
const round = ref(0);
const caches = usePaged(
  () => `${repoRef.value.owner}/${repoRef.value.repo}?${key.value}#${round.value}`,
  (cursor) =>
    call(
      api.GET("/repos/{owner}/{repo}/actions/caches", {
        params: { path: repoRef.value, query: { limit: 50, ...(key.value ? { key: key.value } : {}), ...(cursor ? { cursor } : {}) } },
      }),
    ),
);
const total = computed(() => caches.items.reduce((n, c) => n + c.size, 0));
const canWrite = computed(() => !!repo.data?.viewer_permissions?.includes("repo.actions.write"));

const search = ref(key.value);
const find = () => void router.replace({ query: search.value.trim() ? { key: search.value.trim() } : {} });

const busy = ref("");
const error = ref("");
const notice = ref("");
async function run(what: string, f: () => Promise<string>) {
  busy.value = what;
  error.value = notice.value = "";
  try {
    notice.value = await f();
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = "";
  }
}
const removeOne = (c: ActionsCache) =>
  run(`one:${c.id}`, async () => {
    await done(api.DELETE("/repos/{owner}/{repo}/actions/caches/{cache_id}", { params: { path: { ...repoRef.value, cache_id: c.id } } }));
    return `Deleted the entry ${c.key} at ${refWords(c.ref).text}.`;
  });
const confirming = ref("");
const removeKey = (k: string) =>
  run(`key:${k}`, async () => {
    const r = await call(api.DELETE("/repos/{owner}/{repo}/actions/caches", { params: { path: repoRef.value, query: { key: k } } }));
    confirming.value = "";
    return `Deleted ${plural(r.items.length, "entry", "entries")} with the key ${k}.`;
  });
</script>

<template>
  <div class="container page narrow stack">
    <p class="back"><RouterLink :to="actionsLink(repoRef)" class="small"><Icon name="arrow-left" :size="12" /> Workflow runs</RouterLink></p>
    <div>
      <h2 class="h">Caches</h2>
      <p class="secondary small intro">
        What jobs saved with <span class="mono">actions/cache</span>. A run restores from its own branch, then from its pull request's base and the default branch.
        Entries from fork pull requests and agents are isolated: no trusted run restores them. An entry unused for 7 days is deleted.
      </p>
    </div>
    <form class="field-row" role="search" @submit.prevent="find">
      <label for="cc-key" class="sr-only">Key starts with</label>
      <input id="cc-key" v-model="search" class="input grow" placeholder="Key starts with…" autocomplete="off" spellcheck="false" />
      <button type="submit" class="btn"><Icon name="search" />Find</button>
      <button v-if="key" type="button" class="btn" @click="(search = ''), find()">Clear</button>
    </form>
    <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
    <p v-if="notice" class="small" role="status"><Icon name="check" class="text-success" /> {{ notice }}</p>
    <section class="box" aria-labelledby="cc-h">
      <header class="box-header">
        <h3 id="cc-h" class="h3">{{ key ? `Keys starting ${key}` : "Entries" }}</h3>
        <span v-if="caches.items.length" class="counter">{{ caches.items.length }}{{ caches.next ? "+" : "" }}</span>
        <span class="spacer" />
        <span v-if="caches.items.length" class="small muted">{{ bytes(total) }}{{ caches.next ? " on this page" : "" }}</span>
      </header>
      <ErrorState v-if="caches.error" :error="caches.error" />
      <Loading v-else-if="caches.loading" />
      <p v-else-if="!caches.items.length" class="box-empty">{{ key ? "No entries have a key starting with that." : "No entries: no job has saved one, or they've expired." }}</p>
      <ul v-else class="list">
        <li v-for="c in caches.items" :key="c.id" class="box-row row">
          <Icon name="cache" class="secondary" />
          <div class="grow">
            <div class="line">
              <span class="mono key" :title="c.key">{{ c.key }}</span>
              <span v-if="c.tier === 'isolated'" class="tag tag-outline" title="Saved by a fork pull request's or an agent's run: no trusted run restores it">Isolated</span>
            </div>
            <p class="small secondary">
              <template v-if="refWords(c.ref).pull"><RouterLink :to="pullLink(repoRef, refWords(c.ref).pull!)">{{ refWords(c.ref).text }}</RouterLink></template>
              <template v-else-if="refWords(c.ref).branch"><RouterLink :to="treeLink(repoRef, refWords(c.ref).branch!)" class="mono">{{ refWords(c.ref).text }}</RouterLink></template>
              <span v-else class="mono">{{ c.ref }}</span>
              · {{ bytes(c.size) }} · saved <RelTime :at="c.created_at" /> · last used <RelTime :at="c.last_accessed_at" />
            </p>
          </div>
          <template v-if="canWrite">
            <template v-if="confirming === c.key">
              <button type="button" class="btn btn-small" :disabled="!!busy" @click="confirming = ''">Cancel</button>
              <button type="button" class="btn btn-small btn-danger" :disabled="!!busy" @click="removeKey(c.key)">Delete every “{{ c.key }}”</button>
            </template>
            <template v-else>
              <button type="button" class="btn btn-small" :disabled="!!busy" :title="`Delete every entry with this key, at every branch`" @click="confirming = c.key">All with key…</button>
              <button type="button" class="btn btn-small icon-btn" :disabled="!!busy" :aria-label="`Delete ${c.key} at ${refWords(c.ref).text}`" title="Delete" @click="removeOne(c)">
                <Icon name="trash" />
              </button>
            </template>
          </template>
        </li>
        <LoadMore v-if="caches.next" :loading="caches.loadingMore" @more="caches.more" />
      </ul>
    </section>
  </div>
</template>

<style scoped>
.narrow {
  max-width: 960px;
}

.back,
.intro,
.row p {
  margin: 0;
}

.intro {
  margin-top: var(--space-1);
}

.h {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.h3 {
  margin: 0;
  font-size: var(--font-size-base);
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--space-2) var(--space-3);
}

.grow {
  flex: 1;
  min-width: 12rem;
}

.line {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  min-width: 0;
}

.key {
  overflow-wrap: anywhere;
}

.icon-btn {
  padding: 0 6px;
}
</style>
