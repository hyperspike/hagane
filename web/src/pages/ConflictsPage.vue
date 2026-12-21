<script setup lang="ts">
// A pull request's conflicts with its base, resolved in the browser: each
// conflicted file in an editor with git's markers, a button per conflict
// to take head's side, base's or both; files deleted on one side kept (as
// either side has them) or deleted. Committing merges the base into the
// head with the files as resolved.
import { computed, reactive, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { conflicts, hasMarkers, resolve, type Side } from "@/lib/conflicts";
import { plural } from "@/lib/format";
import { param, pullLink } from "@/lib/links";
import { ApiError, call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { useRepo } from "@/lib/repo";

type PullConflict = components["schemas"]["PullConflict"];
type Choice = "head" | "base" | "delete" | "";
interface FileState {
  text: string;
  choice: Choice;
  /** Each side's text, for keeping a file one side deleted; null where that side has none or it isn't text. */
  sides: { head: string | null; base: string | null } | null;
}

const route = useRoute();
const router = useRouter();
const { ref: repoRef } = useRepo();
const number = computed(() => Number(param(route.params.number)));
const key = computed(() => `${repoRef.value.owner}/${repoRef.value.repo}#${number.value}`);
const path = computed(() => ({ ...repoRef.value, number: number.value }));
const pull = useLoad(key, () => call(api.GET("/repos/{owner}/{repo}/pulls/{number}", { params: { path: path.value } })));
const round = ref(0);
const data = useLoad(() => `${key.value}#${round.value}`, () => call(api.GET("/repos/{owner}/{repo}/pulls/{number}/conflicts", { params: { path: path.value } })));

const editable = (c: PullConflict) => (c.type === "content" || c.type === "add_add") && c.content !== undefined;
const files = reactive<Record<string, FileState>>({});
const current = ref("");
async function side(sha: string, file: string): Promise<string | null> {
  try {
    const b = await call(api.GET("/repos/{owner}/{repo}/blob", { params: { path: repoRef.value, query: { ref: sha, path: file } } }));
    return b.file.binary || b.file.truncated || b.file.encoding !== "utf-8" ? null : b.file.content;
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) return null;
    throw e;
  }
}
watch(
  () => data.data,
  (d) => {
    if (!d) return;
    for (const k of Object.keys(files)) delete files[k];
    for (const c of d.conflicts) {
      files[c.path] = { text: c.content ?? "", choice: "", sides: null };
      if (!editable(c) && c.type !== "binary")
        void Promise.all([side(d.head_sha, c.path), side(d.base_sha, c.path)]).then(([head, base]) => {
          files[c.path]!.sides = { head, base };
        });
    }
    current.value = d.conflicts[0]?.path ?? "";
  },
  { immediate: true },
);

const cur = computed(() => data.data?.conflicts.find((c) => c.path === current.value));
const state = computed(() => files[current.value]);
const hunks = computed(() => (state.value && cur.value && editable(cur.value) ? conflicts(state.value.text) : []));
const take = (n: number, s: Side) => state.value && (state.value.text = resolve(state.value.text, n, s));

function resolved(c: PullConflict): boolean {
  const f = files[c.path];
  if (!f) return false;
  if (editable(c)) return !hasMarkers(f.text);
  if (f.choice === "delete") return true;
  return (f.choice === "head" || f.choice === "base") && typeof f.sides?.[f.choice] === "string";
}
const left = computed(() => (data.data?.conflicts ?? []).filter((c) => !resolved(c)).length);
const why: Record<string, string> = {
  fork_head: "Its branch is in a fork, so resolve them there, on the branch.",
  too_large: "A conflicted file is over 1 MiB, too big to edit here: resolve them on the branch.",
};
const kindWords: Record<string, string> = {
  modify_delete: "Changed on one side, deleted on the other.",
  rename: "Renamed differently on each side.",
  file_directory: "A file on one side, a directory on the other.",
  binary: "A binary file changed on both sides.",
  other: "Git couldn't merge it.",
};

const message = ref("");
const busy = ref(false);
const error = ref("");
const moved = ref(false);
async function commit() {
  const d = data.data!;
  busy.value = true;
  error.value = "";
  moved.value = false;
  try {
    const out = d.conflicts.map((c) => {
      const f = files[c.path]!;
      if (editable(c)) return { path: c.path, content: f.text };
      if (f.choice === "delete") return { path: c.path, delete: true };
      return { path: c.path, content: f.sides![f.choice as "head" | "base"]! };
    });
    await call(
      api.POST("/repos/{owner}/{repo}/pulls/{number}/conflicts", {
        params: { path: path.value },
        body: { sha: d.head_sha, files: out, ...(message.value.trim() ? { commit_message: message.value.trim() } : {}) },
      }),
    );
    await router.push(pullLink(repoRef.value, number.value));
  } catch (e) {
    moved.value = e instanceof ApiError && e.status === 409;
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const reload = () => {
  error.value = "";
  moved.value = false;
  round.value++;
};
const rows = computed(() => Math.min(40, Math.max(8, (state.value?.text.split("\n").length ?? 0) + 1)));
</script>

<template>
  <div class="container page stack">
    <p>
      <RouterLink :to="pullLink(repoRef, number)" class="small"><Icon name="arrow-left" :size="12" /> Back to the pull request</RouterLink>
    </p>
    <ErrorState v-if="pull.error || data.error" :error="(pull.error || data.error)!" />
    <Loading v-else-if="!pull.data || !data.data" />
    <template v-else>
      <header>
        <h1 class="h1">Resolve conflicts</h1>
        <p class="secondary">
          {{ pull.data.issue.title }} <span class="muted">#{{ number }}</span> · merging
          <span class="mono branch">{{ pull.data.base.ref }}</span> into <span class="mono branch">{{ pull.data.head.ref }}</span>
        </p>
      </header>
      <p v-if="!data.data.conflicts.length" class="box box-empty">No conflicts: it merges cleanly now.</p>
      <p v-else-if="!data.data.resolvable" class="box pad" role="alert">
        <Icon name="alert" class="text-danger" /> {{ why[data.data.reason ?? ""] ?? "These can't be resolved here: resolve them on the branch." }}
      </p>
      <div v-else class="layout">
        <nav class="box files" aria-label="Conflicted files">
          <h2 class="box-header h">{{ plural(data.data.conflicts.length, "file") }}</h2>
          <button
            v-for="c in data.data.conflicts"
            :key="c.path"
            type="button"
            class="file"
            :class="{ on: c.path === current }"
            :aria-current="c.path === current ? 'true' : undefined"
            @click="current = c.path"
          >
            <Icon :name="resolved(c) ? 'check' : 'alert'" :class="resolved(c) ? 'text-success' : 'text-attention'" />
            <span class="mono ellipsis">{{ c.path }}</span>
            <span class="sr-only">{{ resolved(c) ? "(resolved)" : "(unresolved)" }}</span>
          </button>
        </nav>

        <section v-if="cur && state" class="box editor" :aria-labelledby="'cf-h'">
          <h2 id="cf-h" class="box-header h mono">{{ cur.path }}</h2>
          <template v-if="editable(cur)">
            <p class="pad small secondary note" role="status">
              <template v-if="hunks.length">{{ plural(hunks.length, "conflict") }} left. Pick a side for each, or edit the file below.</template>
              <template v-else-if="hasMarkers(state.text)">A conflict marker is still in the file: take it out.</template>
              <template v-else><Icon name="check" class="text-success" /> Resolved.</template>
            </p>
            <ol v-if="hunks.length" class="hunks">
              <li v-for="(h, n) in hunks" :key="`${n}:${h.start}`" class="hunk">
                <p class="small strong">Conflict {{ n + 1 }}, at line {{ h.start + 1 }}</p>
                <div class="sides">
                  <div class="side head-side">
                    <p class="small secondary">{{ pull.data.head.ref }} (head)</p>
                    <pre class="mono">{{ h.head.join("\n") || "(nothing)" }}</pre>
                  </div>
                  <div class="side base-side">
                    <p class="small secondary">{{ pull.data.base.ref }} (base)</p>
                    <pre class="mono">{{ h.base.join("\n") || "(nothing)" }}</pre>
                  </div>
                </div>
                <p class="field-row">
                  <button type="button" class="btn btn-small" :aria-label="`Conflict ${n + 1}: use head`" @click="take(n, 'head')">Use head</button>
                  <button type="button" class="btn btn-small" :aria-label="`Conflict ${n + 1}: use base`" @click="take(n, 'base')">Use base</button>
                  <button type="button" class="btn btn-small" :aria-label="`Conflict ${n + 1}: use both`" @click="take(n, 'both')">Use both</button>
                </p>
              </li>
            </ol>
            <div class="pad">
              <label :for="'cf-text'" class="small strong">The file as it will be</label>
              <textarea id="cf-text" v-model="state.text" class="input mono text" :rows="rows" spellcheck="false" autocomplete="off" wrap="off" />
            </div>
          </template>
          <fieldset v-else class="pad plain stack-sm">
            <legend class="small">{{ kindWords[cur.type] ?? cur.message }} <span class="secondary">{{ cur.message }}</span></legend>
            <p v-if="cur.type === 'binary'" class="small">Keep one side's version on the branch, or delete it here.</p>
            <p v-else-if="!state.sides" class="small secondary">Reading each side…</p>
            <label v-if="state.sides?.head != null" class="choice">
              <input v-model="state.choice" type="radio" :name="`cf-${cur.path}`" value="head" />
              <span>Keep the head's version <span class="help small secondary">as {{ pull.data.head.ref }} has it</span></span>
            </label>
            <label v-if="state.sides?.base != null" class="choice">
              <input v-model="state.choice" type="radio" :name="`cf-${cur.path}`" value="base" />
              <span>Keep the base's version <span class="help small secondary">as {{ pull.data.base.ref }} has it</span></span>
            </label>
            <label class="choice">
              <input v-model="state.choice" type="radio" :name="`cf-${cur.path}`" value="delete" />
              <span>Delete it</span>
            </label>
          </fieldset>
        </section>
      </div>

      <form v-if="data.data.resolvable && data.data.conflicts.length" class="box pad stack-sm" aria-label="Commit the merge" @submit.prevent="commit">
        <div class="field">
          <label for="cf-msg">Commit message <span class="muted">(optional)</span></label>
          <input id="cf-msg" v-model="message" class="input" maxlength="1000" :placeholder="`Merge ${pull.data.base.ref} into ${pull.data.head.ref}`" />
        </div>
        <div class="form-actions">
          <button type="submit" class="btn btn-primary" :disabled="busy || left > 0">Commit the merge</button>
          <span class="small secondary" role="status">{{ left ? `${plural(left, "file")} still to resolve` : "Every file is resolved." }}</span>
        </div>
        <p v-if="error" class="text-danger" role="alert">
          {{ error }}
          <button v-if="moved" type="button" class="btn btn-small" @click="reload">Load the conflicts again</button>
        </p>
      </form>
    </template>
  </div>
</template>

<style scoped>
.h1 {
  margin: 0;
  font-size: var(--font-size-h2);
  font-weight: normal;
}

header p {
  margin: var(--space-1) 0 0;
}

.branch {
  padding: 0 4px;
  border-radius: var(--radius-default);
  background: var(--color-surface-inset);
  color: var(--color-text-default);
}

.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.pad {
  padding: var(--space-4);
}

.note {
  margin: 0;
  border-bottom: var(--border-width) solid var(--color-border-subtle);
}

.layout {
  display: grid;
  grid-template-columns: 260px minmax(0, 1fr);
  gap: var(--space-4);
  align-items: start;
}

.files {
  display: flex;
  flex-direction: column;
}

.file {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  padding: 6px var(--space-3);
  border: 0;
  border-top: var(--border-width) solid var(--color-border-subtle);
  background: none;
  color: var(--color-text-default);
  text-align: left;
  cursor: pointer;
  min-width: 0;
}

.file:hover,
.file.on {
  background: var(--color-surface-inset);
}

.file.on {
  box-shadow: inset 2px 0 0 var(--color-accent-border);
}

.hunks {
  list-style: none;
  margin: 0;
  padding: 0;
}

.hunk {
  padding: var(--space-3) var(--space-4);
  border-bottom: var(--border-width) solid var(--color-border-subtle);
}

.hunk p {
  margin: 0 0 var(--space-2);
}

.sides {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: var(--space-2);
  margin-bottom: var(--space-2);
}

.side {
  min-width: 0;
  padding: var(--space-2);
  border: var(--border-width) solid var(--color-border-subtle);
  border-radius: var(--radius-default);
}

.side pre {
  margin: 0;
  overflow-x: auto;
  font-size: var(--font-size-small);
  white-space: pre;
}

.text {
  display: block;
  width: 100%;
  margin-top: var(--space-2);
  font-size: var(--font-size-small);
  line-height: 1.5;
  resize: vertical;
}

.plain {
  margin: 0;
  border: 0;
  min-width: 0;
}

.plain legend {
  margin-bottom: var(--space-2);
  padding: 0;
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.stack-sm p {
  margin: 0;
}

@media (max-width: 767.98px) {
  .layout,
  .sides {
    grid-template-columns: 1fr;
  }
}
</style>
