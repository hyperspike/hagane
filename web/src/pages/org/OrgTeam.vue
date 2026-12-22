<script setup lang="ts">
// Org settings › Teams › one team: its name, description and place in the
// tree; its members and their team roles; the org's repositories it has a
// role on; and deleting it. Those with org.teams.write do all of it; the
// team's maintainers its members, name and description.
import { computed, reactive, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import type { Team, TeamMember } from "@/api/types";
import Avatar from "@/components/Avatar.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { orgSettingsLink, ownerLink, param, repoLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { useOrg } from "@/lib/org";
import { useRoleNames } from "@/lib/roles";
import { session } from "@/lib/session";
import { below, teamTree } from "@/lib/teams";

const route = useRoute();
const router = useRouter();
const { login: org, can } = useOrg();
const slug = computed(() => param(route.params.team));
const path = computed(() => ({ org: org.value, team: slug.value }));
const key = computed(() => `${org.value}/${slug.value}`);

async function all<T>(get: (cursor?: string) => Promise<{ items: T[]; next_cursor?: string | null }>): Promise<T[]> {
  const out: T[] = [];
  let cursor: string | undefined;
  for (let i = 0; i < 20; i++) {
    const p = await get(cursor);
    out.push(...p.items);
    cursor = p.next_cursor ?? undefined;
    if (!cursor) break;
  }
  return out;
}
const q = (cursor?: string) => ({ limit: 100, ...(cursor ? { cursor } : {}) });
const team = useLoad(key, () => call(api.GET("/orgs/{org}/teams/{team}", { params: { path: path.value } })));
const memberRound = ref(0);
const members = useLoad(() => `${key.value}#${memberRound.value}`, () => all<TeamMember>((c) => call(api.GET("/orgs/{org}/teams/{team}/members", { params: { path: path.value, query: q(c) } }))));
const repos = useLoad(key, () => all((c) => call(api.GET("/orgs/{org}/teams/{team}/repos", { params: { path: path.value, query: q(c) } }))));
const teams = useLoad(org, () => all<Team>((c) => call(api.GET("/orgs/{org}/teams", { params: { path: { org: org.value }, query: q(c) } }))));

const orgWrite = computed(() => can("org.teams.write"));
const maintainer = computed(() => !!members.data?.some((m) => m.login === session.user?.login && m.role === "maintainer"));
const canManage = computed(() => orgWrite.value || maintainer.value);
const fromIdp = computed(() => !!team.data?.idp_group);

// Taking members from an IdP group (as SCIM keeps it) instead of adding
// them here, and stopping: either way the members the team had go.
const linking = ref(false);
const group = ref("");
const groups = useLoad(
  () => (linking.value ? org.value : ""),
  () =>
    linking.value
      ? all((c) => call(api.GET("/orgs/{org}/idp-groups", { params: { path: { org: org.value }, query: q(c) } })))
      : Promise.resolve([]),
);
const groupBusy = ref(false);
const groupError = ref("");
async function setGroup(link: boolean) {
  const n = members.data?.length ?? 0;
  const ok = link
    ? confirm(`Take ${team.data?.name}'s members from this group? Its ${n} current member${n === 1 ? "" : "s"} will be removed.`)
    : confirm(`Stop taking ${team.data?.name}'s members from ${team.data?.idp_group?.display_name}? The team will have no members until you add some.`);
  if (!ok) return;
  groupBusy.value = true;
  groupError.value = "";
  try {
    team.data = link
      ? await call(api.PUT("/orgs/{org}/teams/{team}/idp-group", { params: { path: path.value }, body: { group_id: group.value } }))
      : await call(api.DELETE("/orgs/{org}/teams/{team}/idp-group", { params: { path: path.value } }));
    linking.value = false;
    group.value = "";
    memberRound.value++;
  } catch (e) {
    groupError.value = failure(e);
  } finally {
    groupBusy.value = false;
  }
}

// Settings.
const form = reactive({ name: "", description: "", parent: "" });
watch(() => team.data, (t) => t && Object.assign(form, { name: t.name, description: t.description, parent: t.parent ?? "" }), { immediate: true });
const parents = computed(() => {
  const no = below(teams.data ?? [], slug.value);
  return teamTree(teams.data ?? []).filter((x) => !no.has(x.team.slug));
});
const busy = ref(false);
const error = ref("");
const saved = ref(false);
async function act(f: () => Promise<unknown>) {
  busy.value = true;
  error.value = "";
  saved.value = false;
  try {
    await f();
    return true;
  } catch (e) {
    error.value = failure(e);
    return false;
  } finally {
    busy.value = false;
  }
}
const save = () =>
  act(async () => {
    const t = team.data!;
    const body = {
      ...(form.name.trim() !== t.name ? { name: form.name.trim() } : {}),
      ...(form.description !== t.description ? { description: form.description } : {}),
      ...(orgWrite.value && form.parent !== (t.parent ?? "") ? { parent: form.parent } : {}),
    };
    if (!Object.keys(body).length) return;
    team.data = await call(api.PATCH("/orgs/{org}/teams/{team}", { params: { path: path.value }, body }));
    saved.value = true;
  });

// Members.
const reloadMembers = async () => (members.data = await all<TeamMember>((c) => call(api.GET("/orgs/{org}/teams/{team}/members", { params: { path: path.value, query: q(c) } }))));
const who = ref("");
const whoRole = ref<"member" | "maintainer">("member");
const setMember = (login: string, role: "member" | "maintainer") =>
  act(async () => {
    await done(api.PUT("/orgs/{org}/teams/{team}/members/{login}", { params: { path: { ...path.value, login } }, body: { role } }));
    await reloadMembers();
  });
async function addMember() {
  if (await setMember(who.value.trim(), whoRole.value)) who.value = "";
}
const removeMember = (login: string) =>
  act(async () => {
    await done(api.DELETE("/orgs/{org}/teams/{team}/members/{login}", { params: { path: { ...path.value, login } } }));
    await reloadMembers();
  });

// Repositories.
const repoRoles = useRoleNames("repo");
const reloadRepos = async () => (repos.data = await all((c) => call(api.GET("/orgs/{org}/teams/{team}/repos", { params: { path: path.value, query: q(c) } }))));
const repoName = ref("");
const repoRole = ref("read");
const setRepo = (repo: string, role: string) =>
  act(async () => {
    await call(api.PUT("/orgs/{org}/teams/{team}/repos/{repo}", { params: { path: { ...path.value, repo } }, body: { role } }));
    await reloadRepos();
  });
async function addRepo() {
  if (await setRepo(repoName.value.trim(), repoRole.value)) repoName.value = "";
}
const removeRepo = (repo: string) =>
  act(async () => {
    await done(api.DELETE("/orgs/{org}/teams/{team}/repos/{repo}", { params: { path: { ...path.value, repo } } }));
    await reloadRepos();
  });

// Deleting: not while teams are under it.
const children = computed(() => (teams.data ?? []).filter((t) => t.parent === slug.value));
const deleting = ref(false);
const remove = () =>
  act(async () => {
    await done(api.DELETE("/orgs/{org}/teams/{team}", { params: { path: path.value } }));
    await router.push(orgSettingsLink(org.value, "teams"));
  });
</script>

<template>
  <div class="stack">
    <p><RouterLink :to="orgSettingsLink(org, 'teams')" class="small"><Icon name="arrow-left" :size="12" /> Teams</RouterLink></p>
    <ErrorState v-if="team.error" :error="team.error" />
    <Loading v-else-if="!team.data" />
    <template v-else>
      <form class="box" aria-labelledby="tm-h" @submit.prevent="save">
        <h2 id="tm-h" class="box-header h">
          <Icon name="people" />{{ team.data.name }} <span class="muted mono small">@{{ org }}/{{ team.data.slug }}</span>
        </h2>
        <fieldset class="pad stack-sm plain" :disabled="!canManage || busy">
          <div class="field">
            <label for="tm-name">Name</label>
            <input id="tm-name" v-model="form.name" class="input" required maxlength="100" />
          </div>
          <div class="field">
            <label for="tm-desc">Description</label>
            <input id="tm-desc" v-model="form.description" class="input" maxlength="2048" />
          </div>
          <div class="field">
            <label for="tm-parent">Under</label>
            <select id="tm-parent" v-model="form.parent" class="input" :disabled="!orgWrite">
              <option value="">No parent team</option>
              <option v-for="x in parents" :key="x.team.slug" :value="x.team.slug">{{ "  ".repeat(x.depth) }}{{ x.team.name }}</option>
            </select>
            <p class="help small secondary">
              Its members also hold the repository roles of the teams above it.<template v-if="!orgWrite && canManage"> Moving it changes access, so it takes
              those who manage the org's teams.</template>
            </p>
          </div>
          <div v-if="canManage" class="form-actions">
            <button type="submit" class="btn btn-primary">Save</button>
            <span v-if="saved" class="small text-success" role="status">Saved.</span>
          </div>
        </fieldset>
      </form>
      <p v-if="error" class="text-danger" role="alert">{{ error }}</p>

      <section class="box" aria-labelledby="tmm-h">
        <h2 id="tmm-h" class="box-header h">Members</h2>
        <div v-if="fromIdp" class="pad small secondary note field-row">
          <span class="grow">
            Its members come from the IdP group <strong>{{ team.data.idp_group!.display_name }}</strong> ({{ team.data.idp_group!.idp }}), as your identity provider
            keeps it.
          </span>
          <button v-if="orgWrite" type="button" class="btn btn-small" :disabled="groupBusy" @click="setGroup(false)">Unlink group</button>
        </div>
        <form v-else-if="canManage" class="pad field-row note" @submit.prevent="addMember">
          <label for="tm-who" class="sr-only">Login</label>
          <input id="tm-who" v-model="who" class="input grow" placeholder="Login to add" autocomplete="off" spellcheck="false" />
          <label for="tm-whorole" class="sr-only">Team role</label>
          <select id="tm-whorole" v-model="whoRole" class="input">
            <option value="member">Member</option>
            <option value="maintainer">Maintainer</option>
          </select>
          <button type="submit" class="btn btn-primary" :disabled="busy || !who.trim()">Add</button>
        </form>
        <div v-if="orgWrite && !fromIdp" class="pad note small">
          <button v-if="!linking" type="button" class="btn btn-small" @click="linking = true">Take members from an IdP group…</button>
          <form v-else class="field-row" @submit.prevent="setGroup(true)">
            <label for="tm-group" class="sr-only">IdP group</label>
            <select id="tm-group" v-model="group" class="input grow" :disabled="groups.loading">
              <option value="">{{ groups.loading ? "Loading groups…" : groups.data?.length ? "Choose a group…" : "No groups: SCIM hasn't provisioned any" }}</option>
              <option v-for="g in groups.data ?? []" :key="g.id" :value="g.id">{{ g.display_name }} ({{ g.idp }}, {{ g.members_count }})</option>
            </select>
            <button type="submit" class="btn btn-small btn-primary" :disabled="groupBusy || !group">Link</button>
            <button type="button" class="btn btn-small" @click="linking = false">Cancel</button>
          </form>
        </div>
        <p v-if="groupError" class="pad text-danger small" role="alert">{{ groupError }}</p>
        <Loading v-if="!members.data" />
        <p v-else-if="!members.data.length" class="box-empty">No members yet.</p>
        <ul v-else class="list">
          <li v-for="m in members.data" :key="m.login" class="box-row row">
            <Avatar :name="m.login" :size="24" />
            <p class="grow">
              <RouterLink :to="ownerLink(m.login)" class="strong">{{ m.login }}</RouterLink>
              {{ " " }}<span v-if="m.display_name" class="secondary">{{ m.display_name }}</span>
            </p>
            <template v-if="canManage && !fromIdp">
              <label :for="`tm-r-${m.login}`" class="sr-only">Team role of {{ m.login }}</label>
              <select
                :id="`tm-r-${m.login}`"
                :value="m.role"
                class="input input-small"
                :disabled="busy"
                @change="setMember(m.login, ($event.target as HTMLSelectElement).value as 'member' | 'maintainer')"
              >
                <option value="member">Member</option>
                <option value="maintainer">Maintainer</option>
              </select>
              <button type="button" class="btn btn-small" :disabled="busy" :aria-label="`Remove ${m.login} from the team`" @click="removeMember(m.login)">Remove</button>
            </template>
            <span v-else class="small secondary">{{ m.role === "maintainer" ? "Maintainer" : "Member" }}</span>
          </li>
        </ul>
      </section>

      <section class="box" aria-labelledby="tmr-h">
        <h2 id="tmr-h" class="box-header h">Repositories</h2>
        <form v-if="orgWrite" class="pad field-row note" @submit.prevent="addRepo">
          <label for="tm-repo" class="sr-only">Repository</label>
          <input id="tm-repo" v-model="repoName" class="input grow" placeholder="Repository name" autocomplete="off" spellcheck="false" />
          <label for="tm-reporole" class="sr-only">Role</label>
          <select id="tm-reporole" v-model="repoRole" class="input">
            <option v-for="r in repoRoles" :key="r" :value="r">{{ r }}</option>
          </select>
          <button type="submit" class="btn btn-primary" :disabled="busy || !repoName.trim()">Add</button>
        </form>
        <Loading v-if="!repos.data" />
        <p v-else-if="!repos.data.length" class="box-empty">No repositories: the team has a role on none of its own.</p>
        <ul v-else class="list">
          <li v-for="r in repos.data" :key="r.repository" class="box-row row">
            <Icon name="repo" class="muted" />
            <p class="grow"><RouterLink :to="repoLink({ owner: org, repo: r.repository })" class="strong">{{ r.repository }}</RouterLink></p>
            <template v-if="orgWrite">
              <label :for="`tm-rr-${r.repository}`" class="sr-only">Role on {{ r.repository }}</label>
              <select
                :id="`tm-rr-${r.repository}`"
                :value="r.role"
                class="input input-small"
                :disabled="busy"
                @change="setRepo(r.repository, ($event.target as HTMLSelectElement).value)"
              >
                <option v-for="x in repoRoles.includes(r.role) ? repoRoles : [r.role, ...repoRoles]" :key="x" :value="x">{{ x }}</option>
              </select>
              <button type="button" class="btn btn-small" :disabled="busy" :aria-label="`Remove ${r.repository} from the team`" @click="removeRepo(r.repository)">Remove</button>
            </template>
            <span v-else class="small secondary">{{ r.role }}</span>
          </li>
        </ul>
      </section>

      <section v-if="orgWrite" class="box danger" aria-labelledby="tmd-h">
        <h2 id="tmd-h" class="box-header h">Delete this team</h2>
        <div class="pad stack-sm">
          <p class="small secondary">Its members lose the roles it gave them, at once.</p>
          <p v-if="children.length" class="small">
            Teams under it ({{ children.map((c) => c.name).join(", ") }}) must be moved or deleted first.
          </p>
          <p v-else-if="!deleting"><button type="button" class="btn" @click="deleting = true">Delete {{ team.data.name }}…</button></p>
          <p v-else class="field-row">
            <button type="button" class="btn btn-danger" :disabled="busy" @click="remove">Delete team</button>
            <button type="button" class="btn" @click="deleting = false">Cancel</button>
          </p>
        </div>
      </section>
    </template>
  </div>
</template>

<style scoped>
.h {
  display: flex;
  align-items: center;
  gap: var(--space-2);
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

.plain {
  margin: 0;
  border: 0;
  min-width: 0;
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.stack-sm p {
  margin: 0;
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.row {
  gap: var(--space-3);
}

.row p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}

.input-small {
  height: var(--control-height-small);
  padding: 0 8px;
}

.danger {
  border-color: var(--color-danger-bg);
}
</style>
