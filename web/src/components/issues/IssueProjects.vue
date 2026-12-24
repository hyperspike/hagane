<script setup lang="ts">
// The projects an issue is in, in its sidebar, with its Status in each:
// only those the viewer can read. Those who may write to a project change
// the status here, and add the issue to another project of the repo's
// owner, or of their own.
import { computed, onBeforeUnmount, ref, watch } from "vue";
import type { IssueProject, Project, ProjectField } from "@/api/types";
import Icon from "@/components/Icon.vue";
import { projectLink, type RepoRef } from "@/lib/links";
import { addItem, issueProjects, listFields, may, ownerProjects, refusal, setValue } from "@/lib/projectCalls";
import { session } from "@/lib/session";
import type { Thread } from "@/lib/thread";

const props = defineProps<{ t: Thread; repo: RepoRef }>();
const at = computed(() => props.t.at);
const items = ref<IssueProject[]>([]);
const error = ref("");
const busy = ref(false);

async function load() {
  items.value = await issueProjects(at.value);
}
watch(at, () => void load().catch(() => (items.value = [])), { immediate: true });
// Closing or reopening the issue may move its status (a workflow): read again after each write.
props.t.also.push(load);
onBeforeUnmount(() => {
  const k = props.t.also.indexOf(load);
  if (k >= 0) props.t.also.splice(k, 1);
});

const pat = (j: Project) => ({ owner: j.owner.login, project_number: j.number });

// Adding: the open projects of the repo's owner, and your own, that you may write to.
const adding = ref(false);
const offers = ref<Project[]>([]);
async function openAdd() {
  adding.value = !adding.value;
  if (!adding.value) return;
  error.value = "";
  const owners = [...new Set([props.repo.owner, ...(session.user ? [session.user.login] : [])])];
  const pages = await Promise.all(owners.map((o) => ownerProjects(o, "open").catch(() => ({ items: [] as Project[] }))));
  const have = new Set(items.value.map((x) => x.project.id));
  offers.value = pages.flatMap((p) => p.items).filter((j) => may(j, "project.write") && !have.has(j.id));
}
async function add(j: Project) {
  busy.value = true;
  error.value = "";
  try {
    await addItem(pat(j), { repository: `${at.value.owner}/${at.value.repo}`, number: at.value.number });
    adding.value = false;
    await load();
  } catch (e) {
    error.value = refusal(e);
  } finally {
    busy.value = false;
  }
}

// The status, set from here: the project's Status field, read when first changed.
const editing = ref("");
const fields = ref<Record<string, ProjectField | undefined>>({});
async function edit(p: IssueProject) {
  editing.value = editing.value === p.item_id ? "" : p.item_id;
  if (!editing.value || p.project.id in fields.value) return;
  try {
    fields.value[p.project.id] = (await listFields(pat(p.project))).find((f) => f.name === "Status" && f.data_type === "single_select");
  } catch (e) {
    error.value = refusal(e);
  }
}
async function setStatus(p: IssueProject, option: string) {
  const f = fields.value[p.project.id];
  if (!f) return;
  busy.value = true;
  error.value = "";
  try {
    await setValue(pat(p.project), p.item_id, f.id, option || null);
    editing.value = "";
    // Status sets closed may have closed the issue: the page reads it again.
    await props.t.refresh();
  } catch (e) {
    error.value = refusal(e);
  } finally {
    busy.value = false;
  }
}
const current = (p: IssueProject) => fields.value[p.project.id]?.options.find((o) => o.name === p.status)?.id ?? "";
</script>

<template>
  <section v-if="items.length || session.user" class="side-section" aria-labelledby="s-projects">
    <div class="side-head">
      <h2 id="s-projects" class="h2">Projects</h2>
      <button v-if="session.user" type="button" class="btn btn-small icon-btn" aria-label="Add to a project" :aria-expanded="adding" @click="openAdd"><Icon name="gear" /></button>
    </div>
    <ul v-if="adding" class="picker" aria-label="Projects to add this issue to">
      <li v-for="j in offers" :key="j.id">
        <button type="button" class="link-button" :disabled="busy" @click="add(j)"><Icon name="project" />{{ j.owner.login }} / {{ j.title }}</button>
      </li>
      <li v-if="!offers.length" class="small muted">No open project here that you may add to.</li>
    </ul>
    <p v-if="error" class="text-danger small" role="alert">{{ error }}</p>
    <p v-if="!items.length" class="small muted">None</p>
    <ul v-else class="list">
      <li v-for="p in items" :key="p.item_id" class="small">
        <div class="row-line">
          <RouterLink :to="projectLink(p.project.owner.login, p.project.number)" class="grow"><Icon name="project" :size="12" />{{ p.project.title }}</RouterLink>
          <button v-if="may(p.project, 'project.write') && !p.project.closed" type="button" class="btn btn-small icon-btn" :aria-label="`Change the status in ${p.project.title}`" :aria-expanded="editing === p.item_id" @click="edit(p)">
            <Icon name="pencil" />
          </button>
        </div>
        <span class="muted">{{ p.status ?? "No status" }}<template v-if="p.archived"> · archived</template></span>
        <template v-if="editing === p.item_id">
          <label :for="`s-status-${p.item_id}`" class="sr-only">Status in {{ p.project.title }}</label>
          <select v-if="fields[p.project.id]" :id="`s-status-${p.item_id}`" class="input input-small" :value="current(p)" :disabled="busy" @change="setStatus(p, ($event.target as HTMLSelectElement).value)">
            <option value="">No status</option>
            <option v-for="o in fields[p.project.id]!.options" :key="o.id" :value="o.id">{{ o.name }}</option>
          </select>
          <span v-else-if="p.project.id in fields" class="muted">The project has no Status field.</span>
        </template>
      </li>
    </ul>
  </section>
</template>

<style scoped>
.h2 {
  margin: 0;
  font-size: var(--font-size-sm);
  font-weight: var(--font-weight-semibold);
}

.side-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.icon-btn {
  padding: 0 6px;
}

.list,
.picker {
  margin: 0;
  padding: 0;
  list-style: none;
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.list li {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.row-line {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.grow {
  flex: 1;
  min-width: 0;
  overflow-wrap: anywhere;
}

.input-small {
  height: var(--control-height-small);
  padding: 0 8px;
}

.link-button {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-text-link);
  font: inherit;
  font-size: var(--font-size-sm);
  text-align: left;
  cursor: pointer;
}
</style>
