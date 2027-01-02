<script setup lang="ts">
// A project: its views as tabs, and the view shown as a table, a board or
// a roadmap. Each reader sees the items whose issues they can read, and
// counts only those: two people can see the same board with different
// cards. A view's slice narrows it to one value of a field, kept in the
// URL. An item's details open beside the layout.
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import type { ProjectField, ProjectItem, ProjectView } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import ItemPanel from "@/components/projects/ItemPanel.vue";
import ProjectBoard from "@/components/projects/ProjectBoard.vue";
import ProjectRoadmap from "@/components/projects/ProjectRoadmap.vue";
import ProjectTable from "@/components/projects/ProjectTable.vue";
import ViewBar from "@/components/projects/ViewBar.vue";
import { followProjects, type Follow } from "@/lib/chat";
import { param, projectLink, projectSettingsLink, projectsLink, repoLink } from "@/lib/links";
import { useLoad } from "@/lib/load";
import { getProject, listFields, listItems, listViews, may, ownerIssueFields, projectRepos, type ProjectAt } from "@/lib/projectCalls";
import type { ProjectCtx } from "@/lib/projectPage";
import { countFor, issueFieldsSeen, laneFields, laneQuery, lanesOf, type IssueFieldDef } from "@/lib/projects";
import { session } from "@/lib/session";

const route = useRoute();
const router = useRouter();
const at = computed((): ProjectAt => ({ owner: param(route.params.owner), project_number: Number(param(route.params.number)) }));
const viewNumber = computed(() => Number(param(route.params.view)) || 0);
const page = useLoad(
  () => `${at.value.owner}/${at.value.project_number}`,
  async () => {
    const [project, fields, views, repos] = await Promise.all([
      getProject(at.value),
      listFields(at.value),
      listViews(at.value),
      // The repos it is linked to that you can read: shown, never needed.
      projectRepos(at.value).catch(() => []),
    ]);
    return { project, fields, views, linked: repos };
  },
);

// The owner's issue fields, for columns and for setting them in a cell.
const issueDefs = ref<IssueFieldDef[]>([]);
watch(
  () => page.data?.project,
  async (j) => {
    if (!j) return;
    const mine = j.owner.kind === "user" && session.user?.login === j.owner.login;
    issueDefs.value = j.owner.kind === "org" || mine ? await ownerIssueFields(j.owner.login, mine) : [];
  },
);

// No view named: the first.
watch(
  () => [page.data?.views, viewNumber.value] as const,
  ([views, n]) => {
    if (views?.length && !n) void router.replace(projectLink(at.value.owner, at.value.project_number, views[0]!.number));
  },
  { immediate: true },
);
const view = computed(() => page.data?.views.find((v) => v.number === viewNumber.value));
const canWrite = computed(() => may(page.data?.project, "project.write"));

// The filter shown: the view's until another is entered.
const filter = ref("");
watch(
  () => view.value?.filter,
  (f) => (filter.value = f ?? ""),
  { immediate: true },
);
const dirty = computed(() => !!view.value && filter.value !== view.value.filter);

// A slice: one value of the view's slice field, as ?slice=<option or iteration id>.
const sliceField = computed(() => laneFields(page.data?.fields ?? []).find((f) => f.id === view.value?.slice_by));
const slices = computed(() => (sliceField.value ? lanesOf(sliceField.value) : []));
const slice = computed(() => slices.value.find((s) => s.key === route.query.slice));
const archived = computed(() => route.query.archived === "1");
// How many of the view's items each slice holds, in one call; none when it can't be counted.
const sliceCounts = useLoad(
  () => JSON.stringify([at.value, view.value?.number, sliceField.value?.id, dirty.value && filter.value, archived.value]),
  async () => {
    if (!sliceField.value || !view.value) return [];
    const p = await listItems(at.value, {
      view: dirty.value ? undefined : view.value.number,
      q: dirty.value ? filter.value : "",
      archived: archived.value,
      limit: 1,
      countsBy: sliceField.value.id,
    }).catch(() => undefined);
    return p?.counts;
  },
);

const say = reactive({ error: "", status: "" });
const ctx = computed((): ProjectCtx | undefined => {
  const d = page.data;
  const v = view.value;
  if (!d || !v) return undefined;
  return {
    at: at.value,
    project: d.project,
    fields: d.fields,
    view: v,
    issueDefs: issueDefs.value,
    canWrite: canWrite.value && !d.project.closed,
    filter: filter.value,
    dirty: dirty.value,
    q: laneQuery(dirty.value ? filter.value : "", slice.value?.q ?? ""),
    archived: archived.value,
    say,
  };
});
const issueRefs = computed(() => issueFieldsSeen([], issueDefs.value));

function changed(v: ProjectView) {
  const vs = page.data?.views;
  if (!vs) return;
  const k = vs.findIndex((x) => x.number === v.number);
  if (k >= 0) vs[k] = v;
}
// The board edited a column: its field, or the view's limits and hidden columns.
function fieldChanged(f: ProjectField) {
  const fs = page.data?.fields;
  if (!fs) return;
  const k = fs.findIndex((x) => x.id === f.id);
  if (k >= 0) fs[k] = f;
}
function added(v: ProjectView) {
  page.data?.views.push(v);
}
function deleted(n: number) {
  if (!page.data) return;
  page.data.views = page.data.views.filter((v) => v.number !== n);
  void router.push(projectLink(at.value.owner, at.value.project_number, page.data.views[0]?.number));
}

// The item whose details are open, and the layout to tell of changes.
const open = ref<ProjectItem | null>(null);
const layout = ref<{ replace: (it: ProjectItem) => void; drop: (id: string) => void; reload: () => Promise<void>; items: () => ProjectItem[] } | null>(null);
function itemChanged(it: ProjectItem) {
  // Archived or restored: it leaves this list.
  if (it.archived !== archived.value) {
    layout.value?.drop(it.id);
    open.value = null;
    say.status = it.archived ? "Archived." : "Restored.";
    return;
  }
  // A draft made an issue: the layout reads it again.
  if (open.value && open.value.content_type !== it.content_type) void layout.value?.reload();
  else layout.value?.replace(it);
  open.value = it;
}
// Changed so that you can no longer read it: off a confidential issue's assignees.
function itemGone(id: string) {
  layout.value?.drop(id);
  open.value = null;
  say.status = "Changed. You can no longer see it.";
}
function itemRemoved(id: string) {
  layout.value?.drop(id);
  open.value = null;
  say.status = "Removed from the project.";
}
watch(view, () => (open.value = null));
// The repos the items are in, offered for a draft's issue.
const repos = ref<string[]>([]);
watch(open, (it) => {
  if (!it) return;
  const seen = new Set(repos.value);
  for (const x of layout.value?.items() ?? []) if (x.content) seen.add(`${x.content.repository.owner}/${x.content.repository.name}`);
  repos.value = [...seen].sort();
});
// Live (LD1): when someone else changes the project, or an issue on it,
// the view, its fields and its views are read again. Not while you're
// typing in the page: once you leave the field.
let live: Follow | undefined;
const pending = ref(false);
watch(
  () => page.data?.project.id,
  (id) => {
    live?.close();
    live = id ? followProjects([id], () => void refreshLive()) : undefined;
  },
  { immediate: true },
);
function typing() {
  const a = document.activeElement as HTMLElement | null;
  return !!a && (a.tagName === "INPUT" || a.tagName === "TEXTAREA" || a.tagName === "SELECT" || a.isContentEditable);
}
async function refreshLive() {
  if (typing()) {
    pending.value = true;
    return;
  }
  pending.value = false;
  const [fields, views] = await Promise.all([listFields(at.value), listViews(at.value)]).catch(() => [undefined, undefined]);
  if (page.data && fields && views) {
    page.data.fields = fields;
    page.data.views = views;
  }
  await layout.value?.reload();
  const shown = open.value && layout.value?.items().find((x) => x.id === open.value?.id);
  if (shown) open.value = shown;
}
const resume = () => {
  if (pending.value) setTimeout(() => void refreshLive(), 0);
};
onMounted(() => document.addEventListener("focusout", resume));
onBeforeUnmount(() => {
  live?.close();
  document.removeEventListener("focusout", resume);
});

const sliceLink = (key: string) => ({ query: { ...route.query, slice: key === route.query.slice ? undefined : key } });
const archivedLink = computed(() => ({ query: { ...route.query, archived: archived.value ? undefined : "1" } }));
</script>

<template>
  <div class="project-page">
    <div v-if="page.error" class="container page"><ErrorState :error="page.error" /></div>
    <div v-else-if="!page.data" class="container page"><Loading /></div>
    <template v-else>
      <header class="head">
        <div class="title-row">
          <RouterLink :to="projectsLink(page.data.project.owner.login)" class="muted small">{{ page.data.project.owner.login }}'s projects</RouterLink>
        </div>
        <div class="title-row">
          <Icon name="project" />
          <h1 class="title">{{ page.data.project.title }}</h1>
          <span class="tag tag-outline">{{ page.data.project.public ? "Public" : "Private" }}</span>
          <span v-if="page.data.project.closed" class="tag tag-outline"><Icon name="lock" :size="12" />Closed</span>
          <span class="spacer" />
          <RouterLink :to="archivedLink" class="btn btn-small" :class="{ active: archived }"><Icon name="archive" />{{ archived ? "Back to the items" : "Archived items" }}</RouterLink>
          <RouterLink v-if="canWrite" :to="projectSettingsLink(at.owner, at.project_number)" class="btn btn-small"><Icon name="gear" />Settings</RouterLink>
        </div>
        <p v-if="page.data.project.short_description" class="secondary small desc">{{ page.data.project.short_description }}</p>
        <p v-if="page.data.linked.length" class="small linked">
          <span class="muted">Linked to</span>
          <RouterLink v-for="r in page.data.linked" :key="r.id" :to="repoLink({ owner: r.owner.login, repo: r.name })" class="tag tag-outline link-plain">
            <Icon name="repo" :size="12" />{{ r.name }}
          </RouterLink>
        </p>
        <p v-if="page.data.project.closed" class="small muted">This project is closed: its items can't be changed until it is reopened.</p>
      </header>
      <ViewBar
        v-if="view"
        :at="at"
        :views="page.data.views"
        :view="view"
        :fields="page.data.fields"
        :issue-refs="issueRefs"
        :can-write="canWrite"
        :filter="filter"
        :dirty="dirty"
        @apply="(f) => (filter = f)"
        @changed="changed"
        @added="added"
        @deleted="deleted"
      />
      <p v-else-if="viewNumber" class="box box-empty">This project has no view {{ viewNumber }}.</p>
      <p v-if="say.error" class="text-danger small error" role="alert">
        {{ say.error }}
        <button type="button" class="btn btn-small icon-btn" aria-label="Dismiss" @click="say.error = ''"><Icon name="x" /></button>
      </p>
      <p class="sr-only" role="status" aria-live="polite">{{ say.status }}</p>
      <div v-if="ctx" class="body" :class="{ sliced: sliceField }">
        <nav v-if="sliceField" class="slices" :aria-label="`Slices by ${sliceField.name}`">
          <h2 class="slice-head small">{{ sliceField.name }}</h2>
          <RouterLink v-for="s in slices" :key="s.key" :to="sliceLink(s.key)" class="slice small" :class="{ on: slice?.key === s.key }" :aria-current="slice?.key === s.key ? 'true' : undefined">
            <span class="grow">{{ s.name }}</span>
            <span v-if="sliceCounts.data" class="counter" :aria-label="`${countFor(sliceCounts.data, s)} items`">{{ countFor(sliceCounts.data, s) }}</span>
          </RouterLink>
        </nav>
        <div class="layout">
          <p v-if="archived" class="small muted">Archived items: open one's details to restore it.</p>
          <ProjectTable v-if="archived || ctx.view.layout === 'table'" ref="layout" :key="`t${ctx.view.number}`" :ctx="ctx" @open="(it) => (open = it)" />
          <ProjectBoard
            v-else-if="ctx.view.layout === 'board'"
            ref="layout"
            :key="`b${ctx.view.number}`"
            :ctx="ctx"
            @open="(it) => (open = it)"
            @field="fieldChanged"
            @view="changed"
          />
          <ProjectRoadmap v-else ref="layout" :key="`r${ctx.view.number}`" :ctx="ctx" @open="(it) => (open = it)" />
        </div>
      </div>
      <ItemPanel v-if="open && ctx" :key="open.id" :ctx="ctx" :item="open" :repos="repos" @close="open = null" @changed="itemChanged" @removed="itemRemoved" @gone="itemGone" />
    </template>
  </div>
</template>

<style scoped>
.project-page {
  flex: 1;
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  padding: var(--space-3) var(--layout-gutter-default) var(--space-8);
  min-width: 0;
}

.head {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
}

.title-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--space-2);
}

.title {
  margin: 0;
  font-size: var(--font-size-xl, 1.5rem);
}

.desc {
  margin: 0;
}

.linked {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-1);
  margin: 0;
}

.error {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.icon-btn {
  padding: 0 6px;
}

.body {
  display: flex;
  gap: var(--space-3);
  align-items: flex-start;
  min-width: 0;
}

.layout {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.slices {
  flex: 0 0 180px;
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.slice-head {
  margin: 0 0 var(--space-1);
  font-weight: var(--font-weight-semibold);
}

.slice {
  display: flex;
  gap: var(--space-2);
  padding: 4px 8px;
  border-radius: var(--radius-default);
  color: var(--color-text-default);
}

.grow {
  flex: 1;
  min-width: 0;
}

.slice.on {
  background: var(--color-surface-inset);
  font-weight: var(--font-weight-semibold);
}
</style>
