<script setup lang="ts">
// A project's settings: its title and description, closing and deleting
// it (admins); its fields (writers); its workflows (admins change them,
// readers see them); the repos it is linked to (admins link and unlink);
// and who has access (admins).
import { computed, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import type { Project, ProjectField } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import ProjectAccess from "@/components/projects/ProjectAccess.vue";
import ProjectFields from "@/components/projects/ProjectFields.vue";
import ProjectRepos from "@/components/projects/ProjectRepos.vue";
import ProjectWorkflows from "@/components/projects/ProjectWorkflows.vue";
import { param, projectLink, projectSettingsLink, projectsLink, type ProjectSection } from "@/lib/links";
import { useLoad } from "@/lib/load";
import { deleteProject, getProject, listFields, may, refusal, updateProject, type ProjectAt } from "@/lib/projectCalls";

const route = useRoute();
const router = useRouter();
const at = computed((): ProjectAt => ({ owner: param(route.params.owner), project_number: Number(param(route.params.number)) }));
const section = computed(() => param(route.params.section) as ProjectSection);
const page = useLoad(
  () => `${at.value.owner}/${at.value.project_number}`,
  async () => {
    const [project, fields] = await Promise.all([getProject(at.value), listFields(at.value)]);
    return { project, fields };
  },
);
const canWrite = computed(() => may(page.data?.project, "project.write"));
const canAdmin = computed(() => may(page.data?.project, "project.admin"));
const setProject = (j: Project) => page.data && (page.data.project = j);
const setFields = (fs: ProjectField[]) => page.data && (page.data.fields = fs);

const title = ref("");
const description = ref("");
watch(
  () => page.data?.project,
  (j) => {
    title.value = j?.title ?? "";
    description.value = j?.short_description ?? "";
  },
  { immediate: true },
);
const busy = ref(false);
const error = ref("");
const status = ref("");
async function act(f: () => Promise<void>, ok: string) {
  busy.value = true;
  error.value = "";
  status.value = "";
  try {
    await f();
    status.value = ok;
  } catch (e) {
    error.value = refusal(e);
  } finally {
    busy.value = false;
  }
}
const save = () => act(async () => void setProject(await updateProject(at.value, { title: title.value.trim(), short_description: description.value.trim() })), "Saved.");
const setClosed = (closed: boolean) => act(async () => void setProject(await updateProject(at.value, { closed })), closed ? "The project is closed." : "The project is open.");
const sure = ref("");
async function remove() {
  await act(async () => {
    await deleteProject(at.value);
    void router.push(projectsLink(at.value.owner));
  }, "Deleted.");
}
const nav: { section: ProjectSection; name: string }[] = [
  { section: "", name: "General" },
  { section: "fields", name: "Fields" },
  { section: "workflows", name: "Workflows" },
  { section: "repositories", name: "Linked repositories" },
  { section: "access", name: "Access" },
];
</script>

<template>
  <div class="container page stack">
    <ErrorState v-if="page.error" :error="page.error" />
    <Loading v-else-if="!page.data" />
    <template v-else>
      <div class="toolbar">
        <RouterLink :to="projectLink(at.owner, at.project_number)" class="back"><Icon name="arrow-left" />{{ page.data.project.title }}</RouterLink>
      </div>
      <div class="settings-layout">
        <nav class="settings-nav" aria-label="Project settings">
          <RouterLink
            v-for="n in nav"
            :key="n.section"
            :to="projectSettingsLink(at.owner, at.project_number, n.section)"
            :class="{ on: section === n.section }"
            :aria-current="section === n.section ? 'page' : undefined"
          >
            {{ n.name }}
          </RouterLink>
        </nav>
        <div class="settings-main stack">
          <template v-if="section === ''">
            <h2 class="h-section">General</h2>
            <p v-if="!canAdmin" class="small muted">Only the project's admins change these.</p>
            <p v-if="error" class="text-danger small" role="alert">{{ error }}</p>
            <p v-if="status" class="small text-success" role="status">{{ status }}</p>
            <form class="box form" @submit.prevent="save">
              <fieldset class="stack bare" :disabled="!canAdmin || busy">
                <div class="field">
                  <label for="ps-title">Title</label>
                  <input id="ps-title" v-model="title" class="input" maxlength="256" required />
                </div>
                <div class="field">
                  <label for="ps-desc">Short description</label>
                  <input id="ps-desc" v-model="description" class="input" maxlength="256" />
                </div>
                <div class="form-actions">
                  <button type="submit" class="btn btn-primary" :disabled="!title.trim()">Save</button>
                </div>
              </fieldset>
            </form>
            <section v-if="canAdmin" class="box danger-zone" aria-label="Closing and deleting">
              <div class="box-row">
                <span>
                  <strong>{{ page.data.project.closed ? "Reopen the project" : "Close the project" }}</strong>
                  <span class="small muted block">{{ page.data.project.closed ? "Its items can be changed again." : "It stays, to read, and its items can't be changed." }}</span>
                </span>
                <button type="button" class="btn" :disabled="busy" @click="setClosed(!page.data.project.closed)">{{ page.data.project.closed ? "Reopen" : "Close" }}</button>
              </div>
              <div class="box-row">
                <span>
                  <strong>Delete the project</strong>
                  <span class="small muted block">With its fields, views, items and their values. The issues stay.</span>
                </span>
                <span class="field-row">
                  <label for="ps-sure" class="sr-only">Type the project's title to delete it</label>
                  <input id="ps-sure" v-model="sure" class="input input-small" :placeholder="page.data.project.title" autocomplete="off" />
                  <button type="button" class="btn btn-danger" :disabled="busy || sure !== page.data.project.title" @click="remove">Delete</button>
                </span>
              </div>
            </section>
          </template>
          <ProjectFields v-else-if="section === 'fields'" :at="at" :fields="page.data.fields" :can-write="canWrite && !page.data.project.closed" @changed="setFields" />
          <ProjectWorkflows v-else-if="section === 'workflows'" :at="at" :fields="page.data.fields" :can-admin="canAdmin" />
          <ProjectRepos v-else-if="section === 'repositories'" :at="at" :project="page.data.project" :can-admin="canAdmin" />
          <template v-else-if="section === 'access'">
            <ProjectAccess v-if="canAdmin" :at="at" :project="page.data.project" @changed="setProject" />
            <p v-else class="box box-empty">Only the project's admins see and change who has access.</p>
          </template>
        </div>
      </div>
    </template>
  </div>
</template>

<style scoped>
.back {
  display: inline-flex;
  align-items: center;
  gap: var(--space-1);
}

.bare {
  margin: 0;
  padding: 0;
  border: 0;
}

.block {
  display: block;
}

.input-small {
  height: var(--control-height-small);
  padding: 0 8px;
}
</style>
