<script setup lang="ts">
// Org settings › Outside agents (docs/design/wag.md §2.2): the platform
// workspaces bound to the org, and their agents waiting to join it. A
// workspace's new agent's first grant makes a request; an owner approves
// it, which makes it an agent (acting for whoever bound the workspace) or
// a bot of the org, or rejects it. One outside agent is bound on the
// agent's or bot's own page instead.
import { computed, reactive, ref } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { orgAgentLink, orgBotLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { useOrg } from "@/lib/org";
import { useRoleNames } from "@/lib/roles";
import { session } from "@/lib/session";

type Request = components["schemas"]["WagRequest"];
type Workspace = components["schemas"]["WagWorkspace"];
const { login: org, can } = useOrg();
const me = session.user?.login ?? "";
const owner = computed(() => can("org.agents.write"));
const path = computed(() => ({ org: org.value }));
const round = ref(0);
const showRejected = ref(false);
const workspaces = useLoad(
  () => `${org.value}#${round.value}`,
  () => call(api.GET("/orgs/{org}/agent-workspaces", { params: { path: path.value } })),
);
const requests = useLoad(
  () => `${org.value}#${round.value}#${showRejected.value}`,
  () => call(api.GET("/orgs/{org}/agent-requests", { params: { path: path.value, query: showRejected.value ? { state: "all" } : {} } })),
);

const roles = useRoleNames("repo");
const adding = ref(false);
const form = reactive({ issuer: "https://", workspace: "", as: "agent" as "agent" | "bot", scopes: "", repositories: "", grants: [] as { repository: string; role: string }[] });
const grantRepo = ref("");
const grantRole = ref("write");
const busy = ref(false);
const error = ref("");
const words = (s: string) => s.split(/[\s,]+/).filter(Boolean);
function open() {
  error.value = "";
  Object.assign(form, { issuer: "https://", workspace: "", as: can("org.agents.create") ? "agent" : "bot", scopes: "", repositories: "", grants: [] });
  adding.value = true;
}
function addGrant() {
  const r = grantRepo.value.trim();
  if (!r) return;
  form.grants = [...form.grants.filter((g) => g.repository !== r), { repository: r, role: grantRole.value }];
  grantRepo.value = "";
}
async function act(f: () => Promise<unknown>) {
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
async function bind() {
  const body = {
    issuer: form.issuer.trim(),
    workspace: form.workspace.trim(),
    as: form.as,
    ...(words(form.scopes).length ? { scopes: words(form.scopes) } : {}),
    ...(words(form.repositories).length ? { repositories: words(form.repositories) } : {}),
    ...(form.as === "agent" && form.grants.length ? { grants: form.grants } : {}),
  };
  if (await act(() => call(api.POST("/orgs/{org}/agent-workspaces", { params: { path: path.value }, body })))) adding.value = false;
}
async function unbind(w: Workspace) {
  if (!confirm(`Unbind ${w.workspace}? Its waiting agents are forgotten; those already approved stay.`)) return;
  await act(() => done(api.DELETE("/orgs/{org}/agent-workspaces/{workspace_id}", { params: { path: { ...path.value, workspace_id: w.id } } })));
}
const mayUnbind = (w: Workspace) => w.sponsor === me || owner.value;

// Approving: the login (and name) the new agent or bot gets.
const approving = ref<string | null>(null);
const approval = reactive({ login: "", display_name: "" });
const approved = ref<{ login: string; as: "agent" | "bot" } | null>(null);
const slug = (s: string) =>
  s
    .toLowerCase()
    .replace(/[^a-z0-9._-]+/g, "-")
    .replace(/^[^a-z0-9]+|-+$/g, "")
    .slice(0, 60);
function startApprove(r: Request) {
  approved.value = null;
  approving.value = r.id;
  Object.assign(approval, { login: slug(r.nickname) || slug(`wag-${r.agent_id}`), display_name: r.nickname });
}
async function approve(r: Request) {
  let res: { login: string; as: "agent" | "bot" } | undefined;
  const body = { login: approval.login.trim(), ...(approval.display_name.trim() ? { display_name: approval.display_name.trim() } : {}) };
  if (
    await act(async () => {
      res = await call(api.POST("/orgs/{org}/agent-requests/{request_id}/approve", { params: { path: { ...path.value, request_id: r.id } }, body }));
    })
  ) {
    approving.value = null;
    approved.value = res ?? null;
  }
}
async function reject(r: Request) {
  if (!confirm(`Reject ${r.nickname || r.agent_id}? Its grants stay refused until its workspace is unbound.`)) return;
  await act(() => done(api.POST("/orgs/{org}/agent-requests/{request_id}/reject", { params: { path: { ...path.value, request_id: r.id } } })));
}
</script>

<template>
  <div class="stack">
    <div class="head">
      <div>
        <h2 class="h">Outside agents</h2>
        <p class="secondary small intro">
          Agents on other platforms, such as Claude Managed Agents, that call Hagane as an agent or bot of the organization, by workload authorization grants. Bind a
          whole workspace here, and approve each of its agents as it asks; or bind one outside agent on an agent's or bot's own page.
        </p>
      </div>
      <button v-if="!adding && (can('org.agents.create') || can('org.bots.write'))" type="button" class="btn btn-primary" @click="open"><Icon name="plus" />Bind a workspace</button>
    </div>
    <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
    <p v-if="approved" class="text-success small" role="status">
      Approved: it's now
      <RouterLink :to="approved.as === 'agent' ? orgAgentLink(org, approved.login) : orgBotLink(org, approved.login)" class="strong">{{ approved.login }}</RouterLink>.
      Its platform's next grant gets a token.
    </p>

    <form v-if="adding" class="box" aria-label="Bind a workspace" @submit.prevent="bind">
      <h3 class="box-header hh">Bind a workspace</h3>
      <fieldset class="pad stack-sm plain" :disabled="busy">
        <div class="field">
          <label for="ws-iss">Issuer</label>
          <input id="ws-iss" v-model="form.issuer" type="url" class="input mono" required pattern="https://.*" autocomplete="off" spellcheck="false"
            placeholder="https://identity.anthropic.com/issuers/iss_…" />
          <p class="help small secondary">A platform's issuer the enterprise trusts.</p>
        </div>
        <div class="field">
          <label for="ws-ws">Workspace</label>
          <input id="ws-ws" v-model="form.workspace" class="input mono narrow-input" required maxlength="255" autocomplete="off" spellcheck="false" />
          <p class="help small secondary">As its grants name it (<span class="mono">workspace</span>). A workspace is bound to one organization at most.</p>
        </div>
        <div class="field">
          <span class="label">Its agents join as</span>
          <label class="choice"><input v-model="form.as" type="radio" value="agent" :disabled="!can('org.agents.create')" /> Agents acting for you, never doing more than you can</label>
          <label class="choice"><input v-model="form.as" type="radio" value="bot" :disabled="!can('org.bots.write')" /> Bots, acting for no one</label>
        </div>
        <div v-if="form.as === 'agent'" class="field">
          <span class="label">Repo roles each new agent gets</span>
          <ul v-if="form.grants.length" class="grants small">
            <li v-for="g in form.grants" :key="g.repository">
              <span class="mono">{{ g.repository }}</span>: {{ g.role }}
              <button type="button" class="btn btn-small" :aria-label="`Remove ${g.repository}`" @click="form.grants = form.grants.filter((x) => x !== g)">Remove</button>
            </li>
          </ul>
          <div class="field-row">
            <label for="ws-grepo" class="sr-only">Repository</label>
            <input id="ws-grepo" v-model="grantRepo" class="input mono" placeholder="Repository name" autocomplete="off" spellcheck="false" @keydown.enter.prevent="addGrant" />
            <label for="ws-grole" class="sr-only">Role</label>
            <select id="ws-grole" v-model="grantRole" class="input">
              <option v-for="r in roles" :key="r" :value="r">{{ r }}</option>
            </select>
            <button type="button" class="btn" :disabled="!grantRepo.trim()" @click="addGrant">Add</button>
          </div>
        </div>
        <p v-else class="small secondary">Give approved bots access as you would any bot: by team, or as a collaborator.</p>
        <div class="field">
          <label for="ws-scopes">Scopes, at most</label>
          <input id="ws-scopes" v-model="form.scopes" class="input mono" autocomplete="off" spellcheck="false" placeholder="Any they hold" />
        </div>
        <div class="field">
          <label for="ws-repos">Repositories, at most</label>
          <input id="ws-repos" v-model="form.repositories" class="input mono" autocomplete="off" spellcheck="false" placeholder="Any they may work on" />
          <p class="help small secondary">Separated by spaces.</p>
        </div>
        <div class="field-row">
          <button type="submit" class="btn btn-primary">Bind workspace</button>
          <button type="button" class="btn" @click="adding = false">Cancel</button>
        </div>
      </fieldset>
    </form>

    <section class="box" aria-labelledby="rq-h">
      <div class="box-header head-row">
        <h3 id="rq-h" class="hh">Waiting for approval</h3>
        <label class="choice small"><input v-model="showRejected" type="checkbox" /> Show rejected</label>
      </div>
      <ErrorState v-if="requests.error" :error="requests.error" />
      <Loading v-else-if="!requests.data" />
      <p v-else-if="!requests.data.items.length" class="box-empty">No outside agent is waiting.</p>
      <ul v-else class="list">
        <li v-for="r in requests.data.items" :key="r.id" class="row">
          <Icon :name="r.as === 'agent' ? 'cpu' : 'hubot'" class="secondary" />
          <div class="grow">
            <p>
              <span class="strong">{{ r.nickname || r.agent_id }}</span>
              <span v-if="r.state === 'rejected'" class="tag tag-outline">rejected</span>
            </p>
            <p class="small secondary">
              <span class="mono">{{ r.agent_id }}</span> of workspace <span class="mono">{{ r.workspace }}</span>, as {{ r.as === "agent" ? "an agent" : "a bot" }};
              first asked <RelTime :at="r.first_at" />, last <RelTime :at="r.last_at" />.
              <template v-if="r.state === 'rejected' && r.decided_by"> Rejected by {{ r.decided_by }}<template v-if="r.decided_at"> <RelTime :at="r.decided_at" /></template>.</template>
            </p>
            <p v-if="r.sub" class="small secondary mono">{{ r.sub }}</p>
            <form v-if="approving === r.id" class="field-row approve" :aria-label="`Approve ${r.nickname || r.agent_id}`" @submit.prevent="approve(r)">
              <label :for="`ap-login-${r.id}`" class="sr-only">Login</label>
              <input :id="`ap-login-${r.id}`" v-model="approval.login" class="input mono" required pattern="[A-Za-z0-9][A-Za-z0-9._\-]{0,99}" placeholder="Login" autocomplete="off" spellcheck="false" />
              <label :for="`ap-name-${r.id}`" class="sr-only">Display name</label>
              <input :id="`ap-name-${r.id}`" v-model="approval.display_name" class="input" maxlength="200" placeholder="Display name" />
              <button type="submit" class="btn btn-primary" :disabled="busy">Approve</button>
              <button type="button" class="btn" @click="approving = null">Cancel</button>
            </form>
          </div>
          <template v-if="owner && r.state === 'pending' && approving !== r.id">
            <button type="button" class="btn btn-small" :disabled="busy" @click="startApprove(r)">Approve…</button>
            <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="reject(r)">Reject</button>
          </template>
        </li>
      </ul>
      <p v-if="!owner" class="pad small secondary foot">The organization's owners approve them.</p>
    </section>

    <section class="box" aria-labelledby="ws-h">
      <h3 id="ws-h" class="box-header hh">Bound workspaces</h3>
      <ErrorState v-if="workspaces.error" :error="workspaces.error" />
      <Loading v-else-if="!workspaces.data" />
      <p v-else-if="!workspaces.data.items.length" class="box-empty">None.</p>
      <ul v-else class="list">
        <li v-for="w in workspaces.data.items" :key="w.id" class="row">
          <Icon name="link" class="secondary" />
          <div class="grow">
            <p class="mono strong">{{ w.workspace }}</p>
            <p class="small secondary">
              Of <span class="mono">{{ w.issuer }}</span>; its agents join as {{ w.as === "agent" ? `agents acting for ${w.sponsor}` : "bots" }}. Bound
              <RelTime :at="w.created_at" />.
            </p>
            <p class="small">
              <template v-if="w.grants.length">Each gets {{ w.grants.map((g) => `${g.role} on ${g.repository}`).join(", ") }}. </template>
              Scopes: {{ w.scopes?.length ? w.scopes.join(", ") : "any" }}. Repositories: {{ w.repositories?.length ? w.repositories.join(", ") : "any" }}.
              <template v-if="w.pending"> {{ w.pending }} waiting.</template>
            </p>
          </div>
          <button v-if="mayUnbind(w)" type="button" class="btn btn-small btn-danger" :disabled="busy" :aria-label="`Unbind ${w.workspace}`" @click="unbind(w)"><Icon name="trash" /></button>
        </li>
      </ul>
    </section>
  </div>
</template>

<style scoped>
.head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: var(--space-3);
}

.head-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-3);
}

.h {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro {
  margin: var(--space-1) 0 0;
}

.hh {
  margin: 0;
  font-size: var(--font-size-base);
}

.pad {
  padding: var(--space-4);
}

.foot {
  margin: 0;
  border-top: var(--border-width) solid var(--color-border-subtle);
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

.label {
  font-weight: var(--font-weight-semibold);
}

.choice {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  font-weight: normal;
}

.narrow-input {
  max-width: 360px;
}

.grants {
  list-style: none;
  margin: 0 0 var(--space-2);
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.row {
  display: flex;
  align-items: flex-start;
  gap: var(--space-3);
  padding: var(--space-3) var(--space-4);
}

.row + .row {
  border-top: var(--border-width) solid var(--color-border-subtle);
}

.row p {
  margin: 0;
}

.approve {
  margin-top: var(--space-2);
}

.grow {
  flex: 1;
  min-width: 0;
}

.mono {
  word-break: break-all;
}
</style>
