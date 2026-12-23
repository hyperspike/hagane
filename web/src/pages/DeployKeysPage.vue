<script setup lang="ts">
// Settings › Deploy keys: SSH keys that belong to this repo, not to whoever
// added them. Each clones it, and with write pushes to it, under its
// rulesets with no bypass; none reaches another repo.
import { computed, ref } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { useRepo } from "@/lib/repo";

const { ref: repoRef, repo } = useRepo();
const path = computed(() => ({ owner: repoRef.value.owner, repo: repoRef.value.repo }));
const canWrite = computed(() => !!repo.data?.viewer_permissions?.includes("repo.deploykeys.write"));
const round = ref(0);
const keys = useLoad(
  () => `${path.value.owner}/${path.value.repo}#${round.value}`,
  () => call(api.GET("/repos/{owner}/{repo}/deploy-keys", { params: { path: path.value } })),
);
const adding = ref(false);
const title = ref("");
const key = ref("");
const write = ref(false);
const busy = ref(false);
const error = ref("");
const removing = ref("");
const looksPrivate = (k: string) => k.includes("PRIVATE KEY");
async function add() {
  busy.value = true;
  error.value = "";
  try {
    await call(api.POST("/repos/{owner}/{repo}/deploy-keys", { params: { path: path.value }, body: { title: title.value.trim(), key: key.value.trim(), write: write.value } }));
    title.value = "";
    key.value = "";
    write.value = false;
    adding.value = false;
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
async function remove(id: string) {
  busy.value = true;
  error.value = "";
  try {
    await done(api.DELETE("/repos/{owner}/{repo}/deploy-keys/{key_id}", { params: { path: { ...path.value, key_id: id } } }));
    removing.value = "";
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div class="stack">
    <div>
      <h2 class="h1">Deploy keys</h2>
      <p class="secondary intro">
        A deploy key is an SSH key of this repository's, for a server or a pipeline: it clones this repository and no other, and with write access pushes to it,
        under its rulesets. It keeps working when whoever added it leaves.
      </p>
    </div>
    <section class="box" aria-labelledby="dk-h">
      <header class="box-header head">
        <h3 id="dk-h" class="h">Keys</h3>
        <button v-if="canWrite && !adding" type="button" class="btn btn-small btn-primary" @click="adding = true">Add a deploy key</button>
      </header>
      <form v-if="adding" class="pad stack-sm note" aria-label="Add a deploy key" @submit.prevent="add">
        <div class="field">
          <label for="dk-title">Title</label>
          <input id="dk-title" v-model="title" class="input" maxlength="255" required placeholder="Production server" />
        </div>
        <div class="field">
          <label for="dk-key">Public key</label>
          <textarea id="dk-key" v-model="key" class="input mono" rows="3" required spellcheck="false" autocomplete="off" placeholder="ssh-ed25519 AAAA…" />
          <p v-if="looksPrivate(key)" class="help small text-danger">That's a private key. Paste the .pub file's line instead.</p>
          <p v-else class="help small secondary">One line of a .pub file. A key can be only one person's or one repository's.</p>
        </div>
        <label class="small check"><input v-model="write" type="checkbox" /> Allow write access: push branches and tags</label>
        <div class="form-actions">
          <button type="submit" class="btn btn-primary" :disabled="busy || !title.trim() || !key.trim() || looksPrivate(key)">Add key</button>
          <button type="button" class="btn" @click="adding = false">Cancel</button>
        </div>
      </form>
      <p v-if="error" class="text-danger pad err" role="alert">{{ error }}</p>
      <ErrorState v-if="keys.error" :error="keys.error" />
      <Loading v-else-if="!keys.data" />
      <p v-else-if="!keys.data.items.length" class="box-empty">No deploy keys.</p>
      <ul v-else class="list">
        <li v-for="k in keys.data.items" :key="k.id" class="box-row row">
          <Icon name="key" class="muted" />
          <div class="grow">
            <p>
              <strong>{{ k.title }}</strong>
              <span class="tag tag-outline">{{ k.write ? "Read and write" : "Read only" }}</span>
            </p>
            <p class="small mono secondary fp">{{ k.fingerprint }}</p>
            <p class="small secondary">Added <RelTime :at="k.created_at" /><template v-if="k.created_by"> by {{ k.created_by }}</template></p>
          </div>
          <template v-if="canWrite">
            <button v-if="removing !== k.id" type="button" class="btn btn-small" :aria-label="`Delete ${k.title}`" @click="removing = k.id">Delete</button>
            <span v-else class="field-row">
              <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="remove(k.id)">Delete key</button>
              <button type="button" class="btn btn-small" @click="removing = ''">Cancel</button>
            </span>
          </template>
        </li>
      </ul>
    </section>
  </div>
</template>

<style scoped>
.stack {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
}

.h1 {
  margin: 0 0 var(--space-2);
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro {
  margin: 0;
}

.head {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.pad {
  padding: var(--space-4);
}

.err {
  margin: 0;
}

.note {
  border-bottom: var(--border-width) solid var(--color-border-subtle);
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.stack-sm p {
  margin: 0;
}

.check {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.row {
  gap: var(--space-3);
  align-items: flex-start;
}

.row p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}

.fp {
  word-break: break-all;
}
</style>
