<script setup lang="ts">
// Every branch, the default first, each with its tip and a compare link.
// With repo.branches.write: new branch, rename, and the deleted branches to
// restore; with repo.branches.delete: delete. Rulesets may still refuse.
import { computed, reactive, ref } from "vue";
import { api } from "@/api/client";
import type { Branch } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { shortSha } from "@/lib/format";
import { commitLink, compareLink, graphCompareLink, treeLink } from "@/lib/links";
import { call } from "@/lib/load";
import { callSettled, failure } from "@/lib/mutate";
import { usePaged } from "@/lib/paged";
import { useGraphBranches } from "@/lib/graphref";
import { useRepo } from "@/lib/repo";

const { ref: repoRef, repo } = useRepo();
const branches = usePaged(repoRef, (cursor) =>
  call(api.GET("/repos/{owner}/{repo}/branches", { params: { path: repoRef.value, query: { limit: 50, ...(cursor ? { cursor } : {}) } } })),
);
const def = computed(() => repo.data!.default_branch);
const sorted = computed(() => [...branches.items].sort((a, b) => Number(b.name === def.value) - Number(a.name === def.value)));
const writable = computed(() => !repo.data?.archived);
const canWrite = computed(() => writable.value && !!repo.data?.viewer_permissions?.includes("repo.branches.write"));
const canDelete = computed(() => writable.value && !!repo.data?.viewer_permissions?.includes("repo.branches.delete"));

const deleted = usePaged(
  () => (canWrite.value ? repoRef.value : ""),
  (cursor) =>
    canWrite.value
      ? call(api.GET("/repos/{owner}/{repo}/branches", { params: { path: repoRef.value, query: { state: "deleted", limit: 50, ...(cursor ? { cursor } : {}) } } }))
      : Promise.resolve({ items: [] as Branch[] }),
);

const busy = ref("");
const error = ref("");
async function act(key: string, f: () => Promise<void>) {
  busy.value = key;
  error.value = "";
  try {
    await f();
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = "";
  }
}
async function ok(p: Promise<{ response: Response; error?: unknown }>) {
  const r = await p;
  if (!r.response.ok) await call(Promise.resolve({ ...r, data: undefined }));
}

// Branches with a code graph, as is the default: compare their graphs.
const graphs = useGraphBranches();
const graphRefs = computed(() => new Set((graphs.data?.branches ?? []).map((b) => b.ref)));
const graphCompare = (b: Branch) => graphRefs.value.has(def.value) && graphRefs.value.has(b.name) && b.name !== def.value;
// A fork's branch fast-forwards from the branch of the same name it was
// forked from (syncForkBranch); 409 when the two have diverged.
const isFork = computed(() => !!repo.data?.fork_of);
const synced = ref<{ branch: string; text: string }>();
const sync = (b: Branch) =>
  act(`sync:${b.name}`, async () => {
    synced.value = undefined;
    const r = await call(api.POST("/repos/{owner}/{repo}/branches/{branch}/sync", { params: { path: { ...repoRef.value, branch: b.name } } }));
    b.commit = r.commit;
    synced.value = { branch: b.name, text: r.fast_forwarded ? `Fast-forwarded to ${shortSha(r.commit)}.` : "Already up to date." };
  });

const creating = reactive({ open: false, name: "", from: "" });
function startCreate() {
  Object.assign(creating, { open: true, name: "", from: def.value });
}
const create = () =>
  act("create", async () => {
    const b = await call(api.POST("/repos/{owner}/{repo}/branches", { params: { path: repoRef.value }, body: { name: creating.name.trim(), from: creating.from.trim() } }));
    branches.items.push(b);
    creating.open = false;
  });

const renaming = reactive({ from: "", to: "" });
const rename = (b: Branch) =>
  act(`rename:${b.name}`, async () => {
    const r = await callSettled(api.POST("/repos/{owner}/{repo}/branches/{branch}/rename", { params: { path: { ...repoRef.value, branch: b.name } }, body: { new_name: renaming.to.trim() } }));
    if (b.name === def.value && repo.data) repo.data = { ...repo.data, default_branch: r.name };
    Object.assign(b, { name: r.name, commit: r.commit });
    renaming.from = "";
  });

const confirming = ref("");
const remove = (b: Branch) =>
  act(`delete:${b.name}`, async () => {
    await ok(api.DELETE("/repos/{owner}/{repo}/branches/{branch}", { params: { path: { ...repoRef.value, branch: b.name } } }));
    branches.items.splice(branches.items.indexOf(b), 1);
    confirming.value = "";
    deleted.items.unshift({ ...b, deleted_at: new Date().toISOString() });
  });

const restore = (b: Branch) =>
  act(`restore:${b.name}`, async () => {
    const r = await call(api.POST("/repos/{owner}/{repo}/branches/{branch}/restore", { params: { path: { ...repoRef.value, branch: b.name } } }));
    deleted.items.splice(deleted.items.indexOf(b), 1);
    branches.items.push(r);
  });
</script>

<template>
  <div class="container page stack">
    <ErrorState v-if="branches.error" :error="branches.error" />
    <Loading v-else-if="branches.loading" />
    <template v-else>
      <section class="box" aria-labelledby="branches-h">
        <header class="box-header">
          <h2 id="branches-h" class="h">Branches</h2>
          <span class="spacer" />
          <button v-if="canWrite && !creating.open" type="button" class="btn btn-small" @click="startCreate"><Icon name="plus" />New branch</button>
        </header>
        <form v-if="creating.open" class="box-row new" @submit.prevent="create">
          <label for="nb-name" class="sr-only">Branch name</label>
          <input id="nb-name" v-model="creating.name" class="input" placeholder="New branch" required autocomplete="off" spellcheck="false" />
          <label for="nb-from" class="muted">from</label>
          <input id="nb-from" v-model="creating.from" class="input" required autocomplete="off" spellcheck="false" />
          <button type="submit" class="btn btn-primary btn-small" :disabled="!!busy || !creating.name.trim()">Create</button>
          <button type="button" class="btn btn-small" @click="creating.open = false">Cancel</button>
        </form>
        <p v-if="error" class="box-row text-danger" role="alert">{{ error }}</p>
        <ul class="list">
          <li v-for="b in sorted" :key="b.name" class="box-row">
            <Icon name="git-branch" class="secondary" />
            <form v-if="renaming.from === b.name" class="field-row grow" @submit.prevent="rename(b)">
              <label :for="`rn-${b.name}`" class="sr-only">New name for {{ b.name }}</label>
              <input :id="`rn-${b.name}`" v-model="renaming.to" class="input input-small grow" required autocomplete="off" spellcheck="false" />
              <button type="submit" class="btn btn-small btn-primary" :disabled="!!busy || !renaming.to.trim() || renaming.to.trim() === b.name">Rename</button>
              <button type="button" class="btn btn-small" @click="renaming.from = ''">Cancel</button>
            </form>
            <template v-else>
              <RouterLink :to="treeLink(repoRef, b.name)" class="name ellipsis">{{ b.name }}</RouterLink>
              <span v-if="b.name === def" class="tag">Default</span>
              <Icon v-if="b.protected" name="shield-lock" label="Protected" class="secondary" />
              <span class="spacer" />
              <RouterLink :to="commitLink(repoRef, b.commit)" class="sha">{{ shortSha(b.commit) }}</RouterLink>
              <span v-if="synced?.branch === b.name" class="small muted" role="status">{{ synced.text }}</span>
              <button
                v-if="isFork && canWrite"
                type="button"
                class="btn btn-small"
                :disabled="!!busy"
                :title="`Fast-forward ${b.name} from the repository this was forked from`"
                @click="sync(b)"
              >
                <Icon name="sync" />{{ busy === `sync:${b.name}` ? "Syncing…" : "Sync" }}
              </button>
              <RouterLink v-if="b.name !== def" :to="compareLink(repoRef, def, b.name)" class="btn btn-small"><Icon name="git-compare" />Compare</RouterLink>
              <RouterLink
                v-if="graphCompare(b)"
                :to="graphCompareLink(repoRef, '', { head: b.name })"
                class="btn btn-small icon-btn"
                :aria-label="`Compare ${b.name}'s code graph with ${def}'s`"
                title="Compare code graphs"
              >
                <Icon name="graph" />
              </RouterLink>
              <button v-if="canWrite" type="button" class="btn btn-small icon-btn" :aria-label="`Rename ${b.name}`" title="Rename" @click="Object.assign(renaming, { from: b.name, to: b.name })">
                <Icon name="pencil" />
              </button>
              <template v-if="canDelete && b.name !== def">
                <button v-if="confirming !== b.name" type="button" class="btn btn-small icon-btn" :aria-label="`Delete ${b.name}`" title="Delete" @click="confirming = b.name">
                  <Icon name="trash" />
                </button>
                <button v-else type="button" class="btn btn-small btn-danger" :disabled="!!busy" @click="remove(b)">Delete {{ b.name }}?</button>
              </template>
            </template>
          </li>
        </ul>
        <LoadMore v-if="branches.next" :loading="branches.loadingMore" @more="branches.more" />
      </section>
      <section v-if="canWrite && deleted.items.length" class="box" aria-labelledby="deleted-h">
        <header class="box-header"><h2 id="deleted-h" class="h">Deleted branches</h2></header>
        <ul class="list">
          <li v-for="b in deleted.items" :key="b.name" class="box-row">
            <Icon name="git-branch" class="muted" />
            <span class="name ellipsis muted">{{ b.name }}</span>
            <span v-if="b.deleted_at" class="muted small">deleted <RelTime :at="b.deleted_at" /></span>
            <span class="spacer" />
            <span class="sha">{{ shortSha(b.commit) }}</span>
            <button type="button" class="btn btn-small" :disabled="!!busy" @click="restore(b)"><Icon name="undo" />Restore</button>
          </li>
        </ul>
        <LoadMore v-if="deleted.next" :loading="deleted.loadingMore" @more="deleted.more" />
      </section>
    </template>
  </div>
</template>

<style scoped>
.h {
  font-size: var(--font-size-base);
  font-weight: var(--font-weight-medium);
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
.spacer {
  flex: 1;
}

.grow {
  flex: 1;
}

.new {
  flex-wrap: wrap;
}

.icon-btn {
  padding: 0 8px;
}

.input-small {
  height: var(--control-height-small);
  padding: 0 8px;
}
</style>
