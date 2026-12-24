<script setup lang="ts">
// Who may read and change a project: public or private; the role an org's
// members hold on it (a user's project has none); and people and teams
// with their roles. The org's owners administer every project of it and
// aren't listed, nor are members holding only the base role.
import { computed, reactive, ref } from "vue";
import { api } from "@/api/client";
import type { Project, ProjectBaseRole, ProjectCollaborator, ProjectRole } from "@/api/types";
import Avatar from "@/components/Avatar.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { call, useLoad } from "@/lib/load";
import { listCollaborators, refusal, removeCollaborator, removeTeam, setCollaborator, setTeam, updateProject, type ProjectAt } from "@/lib/projectCalls";

const props = defineProps<{ at: ProjectAt; project: Project }>();
const emit = defineEmits<{ changed: [j: Project] }>();
const org = computed(() => props.project.owner.kind === "org");
const people = useLoad(
  () => `${props.at.owner}/${props.at.project_number}`,
  () => listCollaborators(props.at),
);
const teams = useLoad(
  () => (org.value ? props.at.owner : ""),
  () => (org.value ? call(api.GET("/orgs/{org}/teams", { params: { path: { org: props.at.owner } } })).then((p) => p.items.map((t) => t.slug)) : Promise.resolve([])).catch(() => [] as string[]),
);

const ROLES: Record<ProjectRole, string> = { read: "Read", write: "Write", admin: "Admin" };
const BASE: Record<ProjectBaseRole, string> = { none: "No access", read: "Read", write: "Write" };

const busy = ref(false);
const error = ref("");
const status = ref("");
// Drawn again after a refusal, so a control shows what is so, not what was tried.
const drawn = ref(0);
async function act(f: () => Promise<void>, ok: string) {
  busy.value = true;
  error.value = "";
  status.value = "";
  try {
    await f();
    status.value = ok;
  } catch (e) {
    error.value = refusal(e);
    drawn.value++;
  } finally {
    busy.value = false;
  }
}
const setVisibility = (on: boolean) => act(async () => emit("changed", await updateProject(props.at, { public: on })), on ? "The project is public." : "The project is private.");
const setBase = (r: ProjectBaseRole) => act(async () => emit("changed", await updateProject(props.at, { base_role: r })), `Members of ${props.at.owner} hold ${BASE[r].toLowerCase()} now.`);

const who = (c: ProjectCollaborator) => c.user?.login ?? c.team ?? "";
function put(c: ProjectCollaborator) {
  const list = people.data ?? [];
  const k = list.findIndex((x) => (c.team ? x.team === c.team : x.user?.login === c.user?.login));
  if (k >= 0) list[k] = c;
  else list.push(c);
  people.data = [...list];
}
const setRole = (c: ProjectCollaborator, role: ProjectRole) =>
  act(async () => put(c.team ? await setTeam(props.at, c.team, role) : await setCollaborator(props.at, c.user!.login, role)), `${who(c)} holds ${ROLES[role].toLowerCase()} now.`);
const remove = (c: ProjectCollaborator) =>
  act(async () => {
    if (c.team) await removeTeam(props.at, c.team);
    else await removeCollaborator(props.at, c.user!.login);
    people.data = (people.data ?? []).filter((x) => x !== c);
  }, `${who(c)} has no role on it now.`);

const add = reactive({ kind: "user" as "user" | "team", name: "", role: "read" as ProjectRole });
const addOne = () =>
  act(async () => {
    const n = add.name.trim();
    put(add.kind === "team" ? await setTeam(props.at, n, add.role) : await setCollaborator(props.at, n, add.role));
    add.name = "";
  }, `${add.name.trim()} holds ${ROLES[add.role].toLowerCase()} now.`);
</script>

<template>
  <section class="stack" aria-labelledby="pa-head">
    <h2 id="pa-head" class="h-section">Access</h2>
    <p v-if="error" class="text-danger small" role="alert">{{ error }}</p>
    <p v-if="status" class="small text-success" role="status">{{ status }}</p>

    <div :key="drawn" class="box form">
      <fieldset class="field" :disabled="busy">
        <legend class="label">Visibility</legend>
        <label class="choice">
          <input type="radio" name="pa-vis" :checked="project.public" @change="setVisibility(true)" />
          <span>Public <span class="help small">Anyone may read the project. Its items still show only to those who can read their issues.</span></span>
        </label>
        <label class="choice">
          <input type="radio" name="pa-vis" :checked="!project.public" @change="setVisibility(false)" />
          <span>Private <span class="help small">Only those with a role on it, and the org's members by its base role.</span></span>
        </label>
      </fieldset>
      <div v-if="org" class="field">
        <label for="pa-base">Base role for members of {{ at.owner }}</label>
        <select id="pa-base" class="input" :value="project.base_role" :disabled="busy" @change="setBase(($event.target as HTMLSelectElement).value as ProjectBaseRole)">
          <option v-for="(l, k) in BASE" :key="k" :value="k">{{ l }}</option>
        </select>
      </div>
    </div>

    <section class="box" aria-labelledby="pa-people">
      <header class="box-header"><h3 id="pa-people" class="h-sub">People and teams</h3></header>
      <ErrorState v-if="people.error" :error="people.error" />
      <Loading v-else-if="!people.data" />
      <p v-else-if="!people.data.length" class="box-empty">No one has a role on it of their own.</p>
      <ul v-else :key="drawn" class="list">
        <li v-for="c in people.data" :key="c.team ? `t:${c.team}` : `u:${c.user?.login}`" class="box-row">
          <Avatar v-if="c.user" :name="c.user.login" :src="c.user.avatar_url" :size="20" />
          <Icon v-else name="people" />
          <span class="grow">{{ who(c) }}<span v-if="c.team" class="muted small"> (team)</span></span>
          <label :for="`pa-role-${who(c)}`" class="sr-only">Role of {{ who(c) }}</label>
          <select :id="`pa-role-${who(c)}`" class="input input-small" :value="c.role" :disabled="busy" @change="setRole(c, ($event.target as HTMLSelectElement).value as ProjectRole)">
            <option v-for="(l, k) in ROLES" :key="k" :value="k">{{ l }}</option>
          </select>
          <button type="button" class="btn btn-small icon-btn" :disabled="busy" :aria-label="`Take away ${who(c)}'s role`" @click="remove(c)"><Icon name="x" /></button>
        </li>
      </ul>
      <form class="box-row add" @submit.prevent="addOne">
        <label for="pa-kind" class="sr-only">Person or team</label>
        <select id="pa-kind" v-model="add.kind" class="input input-small">
          <option value="user">Person</option>
          <option v-if="org" value="team">Team</option>
        </select>
        <label for="pa-name" class="sr-only">{{ add.kind === "team" ? "The team's slug" : "Login" }}</label>
        <input id="pa-name" v-model="add.name" class="input input-small grow" :placeholder="add.kind === 'team' ? 'Team' : 'Login'" :list="add.kind === 'team' ? 'pa-teams' : undefined" autocomplete="off" spellcheck="false" />
        <datalist id="pa-teams">
          <option v-for="t in teams.data ?? []" :key="t" :value="t" />
        </datalist>
        <label for="pa-add-role" class="sr-only">Role</label>
        <select id="pa-add-role" v-model="add.role" class="input input-small">
          <option v-for="(l, k) in ROLES" :key="k" :value="k">{{ l }}</option>
        </select>
        <button type="submit" class="btn btn-small" :disabled="busy || !add.name.trim()"><Icon name="person-add" />Give the role</button>
      </form>
    </section>
    <p class="small muted">Read sees the project and the items whose issues you can read; write also adds, changes and moves items, fields and views; admin also changes its settings, workflows and who has a role.</p>
  </section>
</template>

<style scoped>
.h-sub {
  margin: 0;
  font-size: var(--font-size-ui-sm);
}

.list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.grow {
  flex: 1;
  min-width: 8rem;
}

.add {
  flex-wrap: wrap;
}

.input-small {
  height: var(--control-height-small);
  padding: 0 8px;
}

.icon-btn {
  padding: 0 6px;
}
</style>
