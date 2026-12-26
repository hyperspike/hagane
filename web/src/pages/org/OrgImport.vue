<script setup lang="ts">
// Org settings › Imports › one: its plan, how far each repository is, and
// what is next: start, sync, finish or cancel. It looks again by itself
// while the server is at work.
import { computed, onBeforeUnmount, reactive, ref, watch } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import type { Visibility } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { plural } from "@/lib/format";
import { asksLfs, blockers, broughtText, cantStart, leftOutLines, repoText, stateText, waitingText, working, type Import } from "@/lib/imports";
import { param, repoLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { useOrg } from "@/lib/org";

const route = useRoute();
const { login, can } = useOrg();
const write = computed(() => can("org.imports.write"));
const id = computed(() => param(route.params.id));
const path = computed(() => ({ org: login.value, import_id: id.value }));
const read = () => call(api.GET("/orgs/{org}/imports/{import_id}", { params: { path: path.value } }));
const imp = useLoad(() => `${login.value}/${id.value}`, read);

const busy = ref(false);
const error = ref("");
let timer: number | undefined;
function again() {
  window.clearTimeout(timer);
  if (!imp.data || !working(imp.data)) return;
  timer = window.setTimeout(async () => {
    const mine = id.value;
    try {
      const i = await read();
      if (mine === id.value && !busy.value) imp.data = i;
    } catch {
      // The next look may do better.
    }
    again();
  }, 3000);
}
watch(() => imp.data, again, { immediate: true });
onBeforeUnmount(() => window.clearTimeout(timer));

async function act(f: () => Promise<Import>) {
  busy.value = true;
  error.value = "";
  try {
    imp.data = await f();
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const start = () => act(() => call(api.POST("/orgs/{org}/imports/{import_id}/start", { params: { path: path.value } })));
const sync = () => act(() => call(api.POST("/orgs/{org}/imports/{import_id}/sync", { params: { path: path.value } })));
const finish = () => {
  const n = (imp.data?.repos ?? []).filter((r) => r.state === "imported").length;
  if (confirm(`Open ${plural(n, "repository", "repositories")}? People can then use them, and nothing more is brought from the source.`))
    void act(() => call(api.POST("/orgs/{org}/imports/{import_id}/finish", { params: { path: path.value } })));
};
const cancel = () => {
  if (confirm("Cancel the import? The repositories it made here, and hasn't opened, are deleted. The source isn't touched."))
    void act(() => call(api.POST("/orgs/{org}/imports/{import_id}/cancel", { params: { path: path.value } })));
};
const acceptLfs = (yes: boolean) => act(() => call(api.PATCH("/orgs/{org}/imports/{import_id}", { params: { path: path.value }, body: { accept_missing_lfs: yes } })));

// Renaming one before the start.
const edit = reactive({ id: "", name: "", visibility: "private" as Visibility });
async function saveRepo() {
  await act(() =>
    call(api.PATCH("/orgs/{org}/imports/{import_id}", { params: { path: path.value }, body: { repos: [{ id: edit.id, name: edit.name.trim(), visibility: edit.visibility }] } })),
  );
  if (!error.value) edit.id = "";
}

const blocked = computed(() => (imp.data ? blockers(imp.data) : []));
const lfs = computed(() => !!imp.data && asksLfs(imp.data));
const over = computed(() => imp.data?.state === "finished" || imp.data?.state === "cancelled");
const failed = computed(() => (imp.data?.repos ?? []).some((r) => r.state === "failed"));
const arrived = computed(() => (imp.data?.repos ?? []).some((r) => r.state === "imported"));
const noteIcon = { error: "x-circle-fill", warning: "alert", info: "info" } as const;
const noteClass = { error: "text-danger", warning: "text-attention", info: "secondary" } as const;
</script>

<template>
  <div class="stack">
    <p class="back"><RouterLink :to="{ name: 'org-imports', params: { org: login } }" class="small"><Icon name="arrow-left" :size="12" /> Imports</RouterLink></p>
    <ErrorState v-if="imp.error" :error="imp.error" />
    <Loading v-else-if="!imp.data" />
    <template v-else>
      <header>
        <h2 class="h-section">
          {{ plural(imp.data.repo_count, "repository", "repositories") }} from {{ imp.data.connection || imp.data.host.replace("https://", "") }}{{ " "
          }}<span class="tag tag-outline" role="status">{{ stateText(imp.data) }}</span>
        </h2>
        <p class="small secondary back">Begun by {{ imp.data.created_by?.login ?? "someone since deleted" }} <RelTime :at="imp.data.created_at" /></p>
      </header>

      <section v-if="write && !over" class="box pad" aria-label="What is next">
        <p v-if="imp.data.state === 'planning'">Finding out what each repository will bring…</p>
        <template v-else-if="imp.data.state === 'planned'">
          <p>Read the plan below. Starting brings the repositories over; they stay closed until you finish.</p>
          <ul v-if="blocked.length" class="notes">
            <li v-for="b in blocked" :key="b" class="small text-danger">{{ b }}</li>
          </ul>
        </template>
        <p v-else-if="imp.data.state === 'importing'">Repositories are arriving. You can leave this page.</p>
        <p v-else>
          Look over what arrived: you can open each repository, and others can't yet. Sync to bring what has changed at the source since. Finish once people have
          stopped pushing there.
        </p>
        <label v-if="lfs && imp.data.state !== 'planning'" class="choice">
          <input type="checkbox" :checked="imp.data.accept_missing_lfs" :disabled="busy" @change="acceptLfs(($event.target as HTMLInputElement).checked)" />
          Import a repository even if some of its Git LFS files can’t come
        </label>
        <div class="form-actions">
          <button v-if="imp.data.state === 'planned'" type="button" class="btn btn-primary" :disabled="busy || !!blocked.length" @click="start">Start</button>
          <template v-if="imp.data.state === 'imported'">
            <button type="button" class="btn btn-primary" :disabled="busy || !arrived" @click="finish">Finish</button>
            <button type="button" class="btn" :disabled="busy" @click="sync"><Icon name="sync" />Sync</button>
            <button v-if="failed" type="button" class="btn" :disabled="busy" @click="start">Try the failed again</button>
          </template>
          <button type="button" class="btn btn-danger" :disabled="busy" @click="cancel">Cancel the import</button>
        </div>
        <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
      </section>

      <ul class="box list" aria-label="Repositories">
        <li v-for="r in imp.data.repos ?? []" :key="r.id" class="box-row">
          <div class="top">
            <Icon name="repo" class="muted" />
            <span class="mono">{{ r.source }}</span>
            <Icon name="arrow-right" :size="12" class="muted" />
            <RouterLink v-if="r.state === 'imported' || r.state === 'finished'" :to="repoLink({ owner: login, repo: r.name })" class="strong">{{ login }}/{{ r.name }}</RouterLink>
            <span v-else class="strong">{{ login }}/{{ r.name }}</span>
            <span class="tag tag-outline">{{ r.visibility }}</span>
            <span class="spacer" />
            <span class="small" :class="r.state === 'failed' || cantStart(r) ? 'text-danger' : 'secondary'">{{ repoText(r) }}</span>
            <button v-if="write && r.state === 'planned' && edit.id !== r.id" type="button" class="btn btn-small" :aria-label="`Change ${r.name}`" @click="Object.assign(edit, { id: r.id, name: r.name, visibility: r.visibility })">
              Change
            </button>
          </div>
          <form v-if="edit.id === r.id" class="top edit" @submit.prevent="saveRepo">
            <label :for="`im-n-${r.id}`" class="small">Name</label>
            <input :id="`im-n-${r.id}`" v-model="edit.name" class="input mono narrow" required pattern="[A-Za-z0-9._\-]{1,100}" autocomplete="off" spellcheck="false" />
            <label :for="`im-v-${r.id}`" class="sr-only">Visibility</label>
            <select :id="`im-v-${r.id}`" v-model="edit.visibility" class="input vis">
              <option value="private">Private</option>
              <option value="internal">Internal</option>
              <option value="public">Public</option>
            </select>
            <button type="submit" class="btn btn-small btn-primary" :disabled="busy">Save</button>
            <button type="button" class="btn btn-small" @click="edit.id = ''">Leave it</button>
          </form>
          <p v-if="r.problem && r.state !== 'planned'" class="small" :class="r.state === 'failed' ? 'text-danger' : 'text-attention'">
            {{ r.problem }}<template v-if="r.retry_at"> Trying again <RelTime :at="r.retry_at" />.</template>
          </p>
          <ul v-if="r.state === 'planned' && r.plan.length" class="notes">
            <li v-for="n in r.plan" :key="n.code" class="small" :class="noteClass[n.level]"><Icon :name="noteIcon[n.level]" :size="12" /> {{ n.message }}</li>
          </ul>
          <template v-if="r.report.branches && (r.state === 'imported' || r.state === 'finished')">
            <p class="small secondary">
              {{ plural(r.report.branches.arrived, "branch", "branches") }} and {{ plural(r.report.tags?.arrived ?? 0, "tag") }}<template v-if="broughtText(r.report)">, {{ broughtText(r.report) }}</template><template v-if="r.report.secrets">
                · <span class="text-attention">{{ plural(r.report.secrets, "secret") }} in its history</span>: {{ (r.report.secret_rules ?? []).map((s) => s.rule).join(", ") }}. Revoke
                any that still work.</template
              >
            </p>
            <p v-if="r.report.reactions && r.report.reactions.source > r.report.reactions.arrived" class="small secondary">
              {{ plural(r.report.reactions.source - r.report.reactions.arrived, "reaction") }} didn't come. Those on reviews and line comments are left behind, and the source no longer says whose some others are.
            </p>
            <details v-if="r.report.lfs && r.report.lfs.source > r.report.lfs.arrived" class="small">
              <summary class="text-attention">{{ plural(r.report.lfs.source - r.report.lfs.arrived, "Git LFS file") }} didn't come</summary>
              <ul class="notes">
                <li v-for="f in r.report.lfs.missing" :key="f.oid"><span class="mono">{{ f.path }}</span>: {{ f.why }}</li>
              </ul>
            </details>
            <p v-if="r.report.pull_heads?.missing.length" class="small text-attention">
              The commits of {{ plural(r.report.pull_heads.source - r.report.pull_heads.arrived, "open pull request") }} aren't here ({{ r.report.pull_heads.missing.map((n) => `#${n}`).join(", ") }}).<template v-if="r.state === 'imported'"> Sync to try for them again.</template>
            </p>
            <p v-if="waitingText(r.report)" class="small secondary">{{ waitingText(r.report) }}</p>
            <p v-if="r.report.personal_projects" class="small secondary">
              {{ plural(r.report.personal_projects, "project") }} {{ r.report.personal_projects === 1 ? "was a person's" : "were people's" }} there, not an org's. {{ r.report.personal_projects === 1 ? "It is" : "They are" }} in this org now, private, like the rest.
            </p>
            <details v-if="leftOutLines(r.report).length" class="small">
              <summary class="text-attention">Some planning has no home here</summary>
              <ul class="notes">
                <li v-for="l in leftOutLines(r.report)" :key="l">{{ l }}</li>
              </ul>
            </details>
          </template>
        </li>
      </ul>
    </template>
  </div>
</template>

<style scoped>
.back {
  margin: 0;
}

.pad {
  padding: var(--space-4);
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.pad p {
  margin: 0;
}

.top {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--space-2);
}

.edit,
.box-row p {
  margin: var(--space-2) 0 0;
}

.box-row {
  display: block;
}

.narrow {
  max-width: 220px;
}

.vis {
  width: auto;
}

.choice {
  font-weight: normal;
}

.list,
.notes {
  list-style: none;
  margin: 0;
  padding: 0;
}

.box-row .notes {
  margin-top: var(--space-2);
}
</style>
