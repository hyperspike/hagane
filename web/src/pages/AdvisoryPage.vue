<script setup lang="ts">
// One security advisory: its severity, weaknesses and affected packages;
// for those who may, editing it, and accepting, publishing, closing or
// reopening it; for its insiders (its managers, author and collaborators),
// its collaborators and its private conversation.
import { computed, ref } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import Avatar from "@/components/Avatar.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import MarkdownInput from "@/components/MarkdownInput.vue";
import RelTime from "@/components/RelTime.vue";
import SafeHtml from "@/components/SafeHtml.vue";
import AdvisoryFields from "@/components/security/AdvisoryFields.vue";
import { ECOSYSTEMS, SEVERITIES, STATES, formOf, severityClass, updateBody, type Advisory, type AdvisoryState } from "@/lib/advisories";
import { advisoriesLink, ownerLink, param } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { useRepo } from "@/lib/repo";

const route = useRoute();
const { ref: repoRef } = useRepo();
const id = computed(() => param(route.params.id));
const path = computed(() => ({ ...repoRef.value, ghsa_id: id.value }));
const round = ref(0);
const adv = useLoad(
  () => `${JSON.stringify(path.value)}#${round.value}`,
  () => call(api.GET("/repos/{owner}/{repo}/security-advisories/{ghsa_id}", { params: { path: path.value, query: { render: "html" } } })),
);
// Its insiders get its collaborators; nobody else does.
const insider = computed(() => !!adv.data?.collaborators);
const comments = useLoad(
  () => (insider.value ? `${JSON.stringify(path.value)}#c${round.value}` : undefined),
  () =>
    insider.value
      ? call(api.GET("/repos/{owner}/{repo}/security-advisories/{ghsa_id}/comments", { params: { path: path.value, query: { render: "html" } } }))
      : Promise.resolve(undefined),
);

const busy = ref(false);
const error = ref("");
async function run(f: () => Promise<unknown>) {
  busy.value = true;
  error.value = "";
  try {
    await f();
    round.value++;
    return true;
  } catch (e) {
    error.value = failure(e);
    return false;
  } finally {
    busy.value = false;
  }
}

const editing = ref(false);
const form = ref(formOf());
function edit(a: Advisory) {
  form.value = formOf(a);
  editing.value = true;
}
async function save() {
  if (await run(() => call(api.PATCH("/repos/{owner}/{repo}/security-advisories/{ghsa_id}", { params: { path: path.value }, body: updateBody(form.value) })))) {
    editing.value = false;
  }
}

/** What a manager may move it to, with the button's words. */
function moves(a: Advisory): { to: AdvisoryState; label: string; primary?: boolean }[] {
  switch (a.state) {
    case "triage":
      return [{ to: "draft", label: "Accept as a draft", primary: true }, { to: "closed", label: "Close the report" }];
    case "draft":
      return [{ to: "published", label: "Publish", primary: true }, { to: "closed", label: "Close the draft" }];
    case "closed":
      return [{ to: a.reported && !a.accepted_at ? "triage" : "draft", label: "Reopen" }];
  }
  return [];
}
const confirming = ref<AdvisoryState | "">("");
async function move(to: AdvisoryState) {
  if (to === "published" && confirming.value !== "published") return void (confirming.value = "published");
  confirming.value = "";
  await run(() => call(api.PATCH("/repos/{owner}/{repo}/security-advisories/{ghsa_id}", { params: { path: path.value }, body: { state: to } })));
}

const login = ref("");
async function addCollaborator() {
  const l = login.value.trim().replace(/^@/, "");
  if (!l) return;
  if (await run(() => call(api.PUT("/repos/{owner}/{repo}/security-advisories/{ghsa_id}/collaborators/{login}", { params: { path: { ...path.value, login: l } } })))) {
    login.value = "";
  }
}
async function removeCollaborator(l: string) {
  await run(() => call(api.DELETE("/repos/{owner}/{repo}/security-advisories/{ghsa_id}/collaborators/{login}", { params: { path: { ...path.value, login: l } } })));
}

const comment = ref("");
async function addComment() {
  if (!comment.value.trim()) return;
  if (await run(() => call(api.POST("/repos/{owner}/{repo}/security-advisories/{ghsa_id}/comments", { params: { path: path.value }, body: { body: comment.value } })))) {
    comment.value = "";
  }
}
</script>

<template>
  <div class="container page stack">
    <p class="small"><RouterLink :to="advisoriesLink(repoRef)"><Icon name="arrow-left" />Security advisories</RouterLink></p>
    <ErrorState v-if="adv.error" :error="adv.error" />
    <Loading v-else-if="!adv.data" />
    <template v-else>
      <header class="head">
        <h1 class="h1">{{ adv.data.summary }}</h1>
        <p class="meta">
          <span class="tag tag-outline">{{ STATES[adv.data.state] }}</span>
          <span v-if="adv.data.severity" class="tag tag-outline" :class="severityClass(adv.data.severity)">{{ SEVERITIES[adv.data.severity] }}</span>
          <span class="mono small">{{ adv.data.ghsa_id }}</span>
          <span class="small secondary">
            <template v-if="adv.data.published_at">Published <RelTime :at="adv.data.published_at" /><template v-if="adv.data.publisher"> by {{ adv.data.publisher.login }}</template></template>
            <template v-else>{{ adv.data.reported ? "Reported" : "Drafted" }} <RelTime :at="adv.data.created_at" /><template v-if="adv.data.author"> by {{ adv.data.author.login }}</template></template>
          </span>
        </p>
        <p v-if="adv.data.state !== 'published'" class="small text-attention private">
          <Icon name="lock" />Private: only those who manage this repository's advisories, its author and its collaborators see it.
        </p>
      </header>
      <p v-if="error" class="text-danger" role="alert">{{ error }}</p>

      <div v-if="adv.data.viewer_can_manage || adv.data.viewer_can_edit" class="actions">
        <button v-if="adv.data.viewer_can_edit && !editing" type="button" class="btn btn-small" @click="edit(adv.data)">Edit</button>
        <template v-if="adv.data.viewer_can_manage">
          <button
            v-for="m in moves(adv.data)"
            :key="m.to"
            type="button"
            class="btn btn-small"
            :class="{ 'btn-primary': m.primary }"
            :disabled="busy"
            @click="move(m.to)"
          >
            {{ m.label }}
          </button>
        </template>
      </div>
      <div v-if="confirming === 'published'" class="box pad confirm" role="alertdialog" aria-labelledby="pub-h">
        <p id="pub-h">
          <strong>Publish {{ adv.data.ghsa_id }}?</strong> Everyone who can see the repository will read it, and it can't be unpublished. Its private conversation stays private.
        </p>
        <div class="form-actions">
          <button type="button" class="btn btn-primary btn-small" :disabled="busy" @click="move('published')">Publish</button>
          <button type="button" class="btn btn-small" @click="confirming = ''">Cancel</button>
        </div>
      </div>

      <form v-if="editing" class="box pad stack" aria-label="Edit the advisory" @submit.prevent="save">
        <AdvisoryFields v-model="form" id-prefix="edit-adv" />
        <div class="form-actions">
          <button type="submit" class="btn btn-primary" :disabled="busy || !form.summary.trim()">Save</button>
          <button type="button" class="btn" @click="editing = false">Cancel</button>
        </div>
      </form>
      <template v-else>
        <div class="grid">
          <section class="box" aria-labelledby="desc-h">
            <h2 id="desc-h" class="box-header h">Description</h2>
            <SafeHtml v-if="adv.data.description_html" :html="adv.data.description_html" class="pad" />
            <p v-else class="pad secondary">No description.</p>
          </section>
          <aside class="side stack">
            <section aria-labelledby="sev-h">
              <h2 id="sev-h" class="h small">Severity</h2>
              <p v-if="adv.data.cvss" class="small">
                <strong :class="severityClass(adv.data.severity)">{{ adv.data.cvss.score.toFixed(1) }}</strong> {{ adv.data.severity ? SEVERITIES[adv.data.severity] : "None" }}<br />
                <span class="mono small secondary vector">{{ adv.data.cvss.vector_string }}</span>
              </p>
              <p v-else class="small">{{ adv.data.severity ? SEVERITIES[adv.data.severity] : "Not given" }}</p>
            </section>
            <section aria-labelledby="cwe-h">
              <h2 id="cwe-h" class="h small">Weaknesses</h2>
              <p v-if="!adv.data.cwe_ids.length" class="small secondary">None given.</p>
              <ul v-else class="plain small">
                <li v-for="c in adv.data.cwe_ids" :key="c">
                  <a :href="`https://cwe.mitre.org/data/definitions/${c.slice(4)}.html`" rel="noopener noreferrer" target="_blank" class="mono">{{ c }}</a>
                </li>
              </ul>
            </section>
            <section v-if="insider" aria-labelledby="col-h">
              <h2 id="col-h" class="h small">Collaborators</h2>
              <p v-if="!adv.data.collaborators?.length" class="small secondary">None.</p>
              <ul v-else class="plain small">
                <li v-for="c in adv.data.collaborators" :key="c.login" class="who">
                  <Avatar :name="c.login" :src="c.avatar_url" :size="16" />
                  <RouterLink :to="ownerLink(c.login)">{{ c.login }}</RouterLink>
                  <button v-if="adv.data.viewer_can_manage" type="button" class="btn-link small" :aria-label="`Remove ${c.login}`" :disabled="busy" @click="removeCollaborator(c.login)">
                    Remove
                  </button>
                </li>
              </ul>
              <form v-if="adv.data.viewer_can_manage && adv.data.state !== 'published'" class="add" aria-label="Add a collaborator" @submit.prevent="addCollaborator">
                <input v-model="login" class="input input-small" placeholder="Login" aria-label="Collaborator's login" />
                <button type="submit" class="btn btn-small" :disabled="busy || !login.trim()">Add</button>
              </form>
            </section>
          </aside>
        </div>

        <section class="box" aria-labelledby="pkg-h">
          <h2 id="pkg-h" class="box-header h">Affected packages</h2>
          <p v-if="!adv.data.vulnerabilities.length" class="pad secondary">None given.</p>
          <table v-else class="table">
            <thead>
              <tr><th scope="col">Package</th><th scope="col">Affected versions</th><th scope="col">Patched versions</th></tr>
            </thead>
            <tbody>
              <tr v-for="(v, i) in adv.data.vulnerabilities" :key="i">
                <td><span class="secondary small">{{ ECOSYSTEMS[v.package.ecosystem] }}</span> <span class="mono">{{ v.package.name }}</span></td>
                <td class="mono">{{ v.vulnerable_version_range || "Every version" }}</td>
                <td class="mono">{{ v.patched_versions || "None yet" }}</td>
              </tr>
            </tbody>
          </table>
        </section>
      </template>

      <section v-if="insider" class="box" aria-labelledby="talk-h">
        <h2 id="talk-h" class="box-header h">Private conversation</h2>
        <ErrorState v-if="comments.error" :error="comments.error" />
        <Loading v-else-if="!comments.data" />
        <template v-else>
          <p v-if="!comments.data.items.length" class="pad secondary">Nothing yet. Only this advisory's insiders read this, even once it is published.</p>
          <ul v-else class="list">
            <li v-for="c in comments.data.items" :key="c.id" class="box-row comment">
              <p class="small secondary">
                <Avatar :name="c.author.login" :src="c.author.avatar_url" :size="16" />
                <strong>{{ c.author.login }}</strong> <RelTime :at="c.created_at" />
              </p>
              <SafeHtml v-if="c.body_html" :html="c.body_html" />
            </li>
          </ul>
          <form class="pad stack" aria-label="Comment" @submit.prevent="addComment">
            <MarkdownInput id="adv-comment" v-model="comment" rows="4" placeholder="Write to the reporter and those who manage advisories" aria-label="Comment" />
            <div class="form-actions">
              <button type="submit" class="btn btn-primary btn-small" :disabled="busy || !comment.trim()">Comment</button>
            </div>
          </form>
        </template>
      </section>
    </template>
  </div>
</template>

<style scoped>
.stack {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.h1 {
  margin: 0 0 var(--space-2);
  font-size: var(--font-size-h2);
}

.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.meta {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  flex-wrap: wrap;
  margin: 0;
}

.private {
  margin: var(--space-2) 0 0;
}

.actions,
.add,
.who {
  display: flex;
  gap: var(--space-2);
  align-items: center;
}

.pad {
  margin: 0;
  padding: var(--space-4);
}

.confirm p {
  margin: 0 0 var(--space-2);
}

.grid {
  display: grid;
  grid-template-columns: minmax(0, 1fr) 16rem;
  gap: var(--space-4);
}

@media (max-width: 768px) {
  .grid {
    grid-template-columns: minmax(0, 1fr);
  }
}

.side p,
.side ul {
  margin: var(--space-1) 0 0;
}

.plain,
.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.vector {
  word-break: break-all;
}

.comment {
  flex-direction: column;
  align-items: stretch;
}

.comment p {
  margin: 0;
}
</style>
