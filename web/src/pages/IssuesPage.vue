<script setup lang="ts">
// A repo's issues: open or closed, filtered by text, label, milestone,
// author, assignee, type and a field's value, all kept in the URL's query
// so a filtered list can be linked to. It sorts by a field too.
import { computed, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import type { Issue, IssueField, IssueType } from "@/api/types";
import Avatar from "@/components/Avatar.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LabelChip from "@/components/LabelChip.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import BulkBar from "@/components/issues/BulkBar.vue";
import ConfidentialTag from "@/components/issues/ConfidentialTag.vue";
import { foreign, from, nameOf } from "@/lib/byline";
import { issueLink, issuesLink, labelsLink, milestonesLink, newIssueLink } from "@/lib/links";
import { call } from "@/lib/load";
import { usePaged } from "@/lib/paged";
import { COLORS, shown } from "@/lib/planning";
import { useRepo } from "@/lib/repo";
import { session } from "@/lib/session";

type Sort = "created" | "updated" | "comments" | "field";
const route = useRoute();
const router = useRouter();
const { ref: repoRef, repo } = useRepo();
const q = (k: string) => (typeof route.query[k] === "string" ? (route.query[k] as string) : "");
const filters = computed(() => ({
  state: q("state") === "closed" ? ("closed" as const) : ("open" as const),
  q: q("q"),
  labels: q("labels"),
  milestone: q("milestone"),
  author: q("author"),
  assignee: q("assignee"),
  confidential: q("confidential") === "true",
  type: q("type"),
  field: q("field"),
  sort: (["updated", "comments", "field"].includes(q("sort")) && (q("sort") !== "field" || q("sort_field")) ? q("sort") : "created") as Sort,
  sortField: q("sort_field"),
}));
const bump = ref(0); // a bulk change reloads the list
const issues = usePaged(
  () => JSON.stringify([repoRef.value, filters.value, bump.value]),
  (cursor) => {
    const f = filters.value;
    const query = {
      state: f.state,
      sort: f.sort,
      limit: 25,
      ...(f.q ? { q: f.q } : {}),
      ...(f.labels ? { labels: f.labels } : {}),
      ...(f.milestone ? { milestone: f.milestone } : {}),
      ...(f.author ? { author: f.author } : {}),
      ...(f.assignee ? { assignee: f.assignee } : {}),
      ...(f.confidential ? { confidential: true } : {}),
      ...(f.type ? { type: f.type } : {}),
      ...(f.field ? { field: [f.field] } : {}),
      ...(f.sort === "field" ? { sort_field: f.sortField, direction: "asc" as const } : {}),
      ...(cursor ? { cursor } : {}),
    };
    return call(api.GET("/repos/{owner}/{repo}/issues", { params: { path: repoRef.value, query } }));
  },
);

// The owner's types and fields, for the filters and sorting.
const types = ref<IssueType[]>([]);
const fields = ref<IssueField[]>([]);
watch(
  repoRef,
  async (r) => {
    try {
      const [ts, fs] = await Promise.all([
        call(api.GET("/repos/{owner}/{repo}/issue-types", { params: { path: r } })),
        call(api.GET("/repos/{owner}/{repo}/issue-fields", { params: { path: r } })),
      ]);
      types.value = ts.items;
      fields.value = fs.items;
    } catch {
      types.value = [];
      fields.value = [];
    }
  },
  { immediate: true },
);
const sortKey = computed(() => (filters.value.sort === "field" ? `field:${filters.value.sortField}` : filters.value.sort));
const sortBy = (v: string) => go(v.startsWith("field:") ? { sort: "field", sort_field: v.slice(6) } : { sort: v, sort_field: "" });
const fieldLink = (name: string, value: string) => issuesLink(repoRef.value, withFilters({ field: `${name}:${value}` }));

/** The query with some filters changed; empty values drop out. */
function withFilters(change: Record<string, string>): Record<string, string> {
  const out: Record<string, string> = {};
  for (const [k, v] of Object.entries({ ...route.query, ...change })) if (typeof v === "string" && v) out[k] = v;
  if (out.state === "open") delete out.state;
  if (out.sort === "created") delete out.sort;
  return out;
}
const go = (change: Record<string, string>) => router.push(issuesLink(repoRef.value, withFilters(change)));
const search = ref(filters.value.q);
watch(() => filters.value.q, (v) => (search.value = v));
const filtered = computed(() => ["q", "labels", "milestone", "author", "assignee", "confidential", "type", "field"].some((k) => q(k)));
const canCreate = computed(() => !repo.data?.archived && !!repo.data?.viewer_permissions?.includes("repo.issues.create"));
const labelLink = (name: string) => issuesLink(repoRef.value, withFilters({ labels: name }));
// Pinned issues (D4), above an unfiltered list of open ones.
const pinned = ref<Issue[]>([]);
async function loadPins() {
  try {
    pinned.value = (await call(api.GET("/repos/{owner}/{repo}/issues/pinned", { params: { path: repoRef.value } }))).items;
  } catch {
    pinned.value = [];
  }
}
watch(repoRef, loadPins, { immediate: true });
const showPins = computed(() => pinned.value.length > 0 && filters.value.state === "open" && !filtered.value);

// Ticking issues to change them together, for triagers.
const canTriage = computed(() => !repo.data?.archived && !!repo.data?.viewer_permissions?.includes("repo.issues.triage"));
const picked = ref<number[]>([]);
watch(() => JSON.stringify([repoRef.value, filters.value]), () => (picked.value = []));
function tick(n: number, on: boolean) {
  picked.value = on ? [...picked.value, n] : picked.value.filter((x) => x !== n);
}
const allPicked = computed(() => issues.items.length > 0 && issues.items.every((i) => picked.value.includes(i.number)));
const tickAll = (on: boolean) => (picked.value = on ? issues.items.map((i) => i.number) : []);
function bulkDone() {
  picked.value = [];
  bump.value++;
  void loadPins();
}
const commentsLabel = (i: Issue) => `${i.comments} comment${i.comments === 1 ? "" : "s"}`;
</script>

<template>
  <div class="container page stack">
    <div class="toolbar">
      <form class="search" role="search" @submit.prevent="go({ q: search.trim() })">
        <label for="iq" class="sr-only">Search issues</label>
        <input id="iq" v-model="search" class="input" type="search" placeholder="Search issues" autocomplete="off" />
      </form>
      <RouterLink :to="labelsLink(repoRef)" class="btn"><Icon name="tag" />Labels</RouterLink>
      <RouterLink :to="milestonesLink(repoRef)" class="btn"><Icon name="milestone" />Milestones</RouterLink>
      <RouterLink v-if="canCreate" :to="newIssueLink(repoRef)" class="btn btn-primary">New issue</RouterLink>
    </div>
    <p v-if="filtered" class="small">
      <RouterLink :to="issuesLink(repoRef, filters.state === 'closed' ? { state: 'closed' } : {})" class="clear"><Icon name="x" />Clear filters</RouterLink>
    </p>
    <section v-if="showPins" class="pins" aria-label="Pinned issues">
      <RouterLink v-for="i in pinned" :key="i.id" :to="issueLink(repoRef, i.number)" class="pin box">
        <span class="muted small"><Icon name="pin" :size="12" />Pinned · #{{ i.number }}</span>
        <strong class="title">{{ i.title }}</strong>
        <span class="muted small"><Icon name="comment" :size="12" />{{ i.comments }}</span>
      </RouterLink>
    </section>
    <section class="box" aria-label="Issues">
      <header v-if="picked.length" class="box-header">
        <input type="checkbox" :checked="allPicked" aria-label="Select every issue shown" @change="tickAll(($event.target as HTMLInputElement).checked)" />
        <BulkBar :numbers="picked" @done="bulkDone" @clear="picked = []" />
      </header>
      <header v-else class="box-header">
        <input v-if="canTriage && issues.items.length" type="checkbox" :checked="false" aria-label="Select every issue shown" @change="tickAll(($event.target as HTMLInputElement).checked)" />
        <nav class="states" aria-label="State">
          <RouterLink :to="issuesLink(repoRef, withFilters({ state: 'open' }))" :class="{ on: filters.state === 'open' }" :aria-current="filters.state === 'open' ? 'page' : undefined">
            <Icon name="issue-opened" />Open
          </RouterLink>
          <RouterLink :to="issuesLink(repoRef, withFilters({ state: 'closed' }))" :class="{ on: filters.state === 'closed' }" :aria-current="filters.state === 'closed' ? 'page' : undefined">
            <Icon name="check" />Closed
          </RouterLink>
        </nav>
        <span class="spacer" />
        <RouterLink
          v-if="session.user"
          :to="issuesLink(repoRef, withFilters({ confidential: filters.confidential ? '' : 'true' }))"
          class="only small"
          :class="{ on: filters.confidential }"
          :title="filters.confidential ? 'Show every issue' : 'Show only confidential issues'"
          :aria-current="filters.confidential ? 'true' : undefined"
        >
          <Icon name="eye-closed" />Confidential
        </RouterLink>
        <template v-if="types.length">
          <label for="itype" class="sr-only">Type</label>
          <select id="itype" class="input input-small" :value="filters.type" @change="go({ type: ($event.target as HTMLSelectElement).value })">
            <option value="">Any type</option>
            <option value="none">No type</option>
            <option v-for="ty in types" :key="ty.id" :value="ty.name">{{ ty.name }}</option>
          </select>
        </template>
        <label for="isort" class="sr-only">Sort</label>
        <select id="isort" class="input input-small" :value="sortKey" @change="sortBy(($event.target as HTMLSelectElement).value)">
          <option value="created">Newest</option>
          <option value="updated">Recently updated</option>
          <option value="comments">Most commented</option>
          <option v-for="f in fields.filter((x) => x.is_enabled)" :key="f.id" :value="`field:${f.name}`">By {{ f.name }}</option>
        </select>
      </header>
      <ErrorState v-if="issues.error" :error="issues.error" />
      <Loading v-else-if="issues.loading" />
      <p v-else-if="!issues.items.length" class="box-empty">
        {{ filtered ? "No issues match." : filters.state === "open" ? "No open issues." : "No closed issues." }}
      </p>
      <ul v-else class="list">
        <li v-for="i in issues.items" :key="i.id" class="box-row issue">
          <input v-if="canTriage" type="checkbox" class="tick" :checked="picked.includes(i.number)" :aria-label="`Select #${i.number}`" @change="tick(i.number, ($event.target as HTMLInputElement).checked)" />
          <Icon v-if="i.state === 'open'" name="issue-opened" class="text-success" label="Open" />
          <Icon v-else-if="i.state_reason === 'not_planned' || i.state_reason === 'duplicate'" name="skip" class="muted" label="Closed as not planned" />
          <Icon v-else name="issue-closed" class="done" label="Closed" />
          <div class="main">
            <div class="title-line">
              <LabelChip v-if="i.type" :name="i.type.name" :color="COLORS[i.type.color]" :description="i.type.description" :to="issuesLink(repoRef, withFilters({ type: i.type.name }))" />
              <RouterLink :to="issueLink(repoRef, i.number)" class="title">{{ i.title }}</RouterLink>
              <ConfidentialTag v-if="i.confidential" />
              <LabelChip v-for="l in i.labels" :key="l.id" :name="l.name" :color="l.color" :description="l.description" :to="labelLink(l.name)" />
            </div>
            <p class="muted small">
              #{{ i.number }}
              <template v-if="i.state === 'open'">opened <RelTime :at="i.created_at" /></template>
              <template v-else-if="i.closed_at">closed <RelTime :at="i.closed_at" /></template>
              by <template v-if="foreign(i.author)">{{ nameOf(i.author) }} ({{ from(i.author) }})</template><RouterLink v-else :to="issuesLink(repoRef, withFilters({ author: i.author.login }))" class="link-plain">{{ i.author.login }}</RouterLink>
              <template v-if="i.milestone">
                · <RouterLink :to="issuesLink(repoRef, withFilters({ milestone: i.milestone.id }))" class="link-plain"><Icon name="milestone" :size="12" />{{ i.milestone.title }}</RouterLink>
              </template>
              <template v-for="v in i.issue_field_values" :key="v.issue_field_id">
                · <RouterLink :to="fieldLink(v.name, shown(v))" class="link-plain">{{ v.name }}: {{ shown(v) }}</RouterLink>
              </template>
            </p>
          </div>
          <div class="meta">
            <Icon v-if="i.locked" name="lock" class="muted" label="Locked" />
            <span class="assignees">
              <RouterLink v-for="a in i.assignees" :key="a.login" :to="issuesLink(repoRef, withFilters({ assignee: a.login }))" :title="`Assigned to ${a.login}`" :aria-label="`Assigned to ${a.login}`">
                <Avatar :name="a.login" :src="a.avatar_url" :size="20" />
              </RouterLink>
            </span>
            <RouterLink v-if="i.comments" :to="issueLink(repoRef, i.number)" class="comments muted" :aria-label="commentsLabel(i)"><Icon name="comment" />{{ i.comments }}</RouterLink>
          </div>
        </li>
      </ul>
      <LoadMore v-if="issues.next" :loading="issues.loadingMore" @more="issues.more" />
    </section>
  </div>
</template>

<style scoped>
.toolbar {
  display: flex;
  gap: var(--space-2);
  flex-wrap: wrap;
}

.search {
  flex: 1;
  min-width: 200px;
}

.search .input {
  width: 100%;
}

.clear {
  display: inline-flex;
  align-items: center;
  gap: var(--space-1);
}

.states {
  display: flex;
  gap: var(--space-4);
}

.only,
.states a {
  display: inline-flex;
  align-items: center;
  gap: var(--space-1);
  color: var(--color-text-secondary);
  text-decoration: none;
}

.only.on,
.states a.on {
  color: var(--color-text-strong);
  font-weight: var(--font-weight-semibold);
}

.spacer {
  flex: 1;
}

.input-small {
  height: var(--control-height-small);
  padding: 0 8px;
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.issue {
  align-items: flex-start;
}

.issue > :first-child,
.issue > .tick + * {
  margin-top: 3px;
}

.pins {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(220px, 1fr));
  gap: var(--space-2);
}

.pin {
  display: grid;
  gap: var(--space-1);
  padding: var(--space-3);
  color: inherit;
  text-decoration: none;
}

.pin:hover .title {
  color: var(--color-text-link);
}

.main {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.title-line {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-1) var(--space-2);
}

.title {
  font-weight: var(--font-weight-semibold);
  color: var(--color-text-strong);
}

.done {
  color: var(--color-text-secondary);
}

.meta {
  display: flex;
  align-items: center;
  gap: var(--space-3);
}

.assignees {
  display: flex;
  gap: 2px;
}

.comments {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  text-decoration: none;
}
</style>
