<script setup lang="ts">
// Org settings › Agents › one agent: who it acts for; its name and
// description; the repositories it may work on and its role on each; its
// tokens; and deleting it. Its human and the org's owners manage it.
import { computed, reactive, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import type { CreateWorkloadToken } from "@/api/types";
import Avatar from "@/components/Avatar.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import WorkloadTokens from "@/components/WorkloadTokens.vue";
import { orgSettingsLink, ownerLink, param, repoLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { useOrg } from "@/lib/org";
import { useRoleNames } from "@/lib/roles";
import { session } from "@/lib/session";

const route = useRoute();
const router = useRouter();
const { login: org } = useOrg();
const login = computed(() => param(route.params.login));
const path = computed(() => ({ org: org.value, login: login.value }));
const key = computed(() => `${org.value}/${login.value}`);
const agent = useLoad(key, () => call(api.GET("/orgs/{org}/agents/{login}", { params: { path: path.value } })));
// The org's owners manage every agent; others only their own.
const me = session.user?.login ?? "";
const myRole = useLoad(org, () =>
  me ? call(api.GET("/orgs/{org}/members/{login}", { params: { path: { org: org.value, login: me } } })).then((m) => m.role, () => "") : Promise.resolve(""),
);
const mine = computed(() => agent.data?.on_behalf_of === me);
const canManage = computed(() => mine.value || myRole.data === "owner");

const form = reactive({ display_name: "", description: "" });
watch(() => agent.data, (a) => a && Object.assign(form, { display_name: a.display_name, description: a.description }), { immediate: true });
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
    const a = agent.data!;
    const body = {
      ...(form.display_name !== a.display_name ? { display_name: form.display_name } : {}),
      ...(form.description !== a.description ? { description: form.description } : {}),
    };
    if (!Object.keys(body).length) return;
    agent.data = await call(api.PATCH("/orgs/{org}/agents/{login}", { params: { path: path.value }, body }));
    saved.value = true;
  });

// Repositories.
const roles = useRoleNames("repo");
const repoName = ref("");
const repoRole = ref("write");
const reload = async () => (agent.data = await call(api.GET("/orgs/{org}/agents/{login}", { params: { path: path.value } })));
const setRepo = (repo: string, role: string) =>
  act(async () => {
    await call(api.PUT("/orgs/{org}/agents/{login}/repos/{repo}", { params: { path: { ...path.value, repo } }, body: { role } }));
    await reload();
  });
async function addRepo() {
  if (await setRepo(repoName.value.trim(), repoRole.value)) repoName.value = "";
}
const removeRepo = (repo: string) =>
  act(async () => {
    await done(api.DELETE("/orgs/{org}/agents/{login}/repos/{repo}", { params: { path: { ...path.value, repo } } }));
    await reload();
  });

const tokens = {
  list: () => call(api.GET("/orgs/{org}/agents/{login}/tokens", { params: { path: path.value } })),
  mint: (body: CreateWorkloadToken) => call(api.POST("/orgs/{org}/agents/{login}/tokens", { params: { path: path.value }, body })),
  revoke: (token_id: string) => done(api.DELETE("/orgs/{org}/agents/{login}/tokens/{token_id}", { params: { path: { ...path.value, token_id } } })),
};

const deleting = ref(false);
const remove = () =>
  act(async () => {
    await done(api.DELETE("/orgs/{org}/agents/{login}", { params: { path: path.value } }));
    await router.push(orgSettingsLink(org.value, "agents"));
  });
</script>

<template>
  <div class="stack">
    <p><RouterLink :to="orgSettingsLink(org, 'agents')" class="small"><Icon name="arrow-left" :size="12" /> Agents</RouterLink></p>
    <ErrorState v-if="agent.error" :error="agent.error" />
    <Loading v-else-if="!agent.data" />
    <template v-else>
      <form class="box" aria-labelledby="ag-h" @submit.prevent="save">
        <h2 id="ag-h" class="box-header h">
          <Avatar :name="agent.data.login" :size="20" />{{ agent.data.login }} <span class="tag tag-outline">agent</span>
          <span class="small secondary created">made <RelTime :at="agent.data.created_at" /></span>
        </h2>
        <p class="pad note small for">
          Acts for <RouterLink :to="ownerLink(agent.data.on_behalf_of)" class="strong">{{ agent.data.on_behalf_of }}</RouterLink
          ><template v-if="mine"> (you)</template>, and can never do more than they can.
        </p>
        <fieldset class="pad stack-sm plain" :disabled="!canManage || busy">
          <div class="field">
            <label for="ag-name">Display name</label>
            <input id="ag-name" v-model="form.display_name" class="input" maxlength="255" />
          </div>
          <div class="field">
            <label for="ag-desc">Description</label>
            <input id="ag-desc" v-model="form.description" class="input" maxlength="2048" />
          </div>
          <div v-if="canManage" class="form-actions">
            <button type="submit" class="btn btn-primary">Save</button>
            <span v-if="saved" class="small text-success" role="status">Saved.</span>
          </div>
        </fieldset>
      </form>
      <p v-if="error" class="text-danger" role="alert">{{ error }}</p>

      <section class="box" aria-labelledby="agr-h">
        <h2 id="agr-h" class="box-header h">Repositories</h2>
        <form v-if="canManage" class="pad field-row note" @submit.prevent="addRepo">
          <label for="ag-repo" class="sr-only">Repository</label>
          <input id="ag-repo" v-model="repoName" class="input mono grow" placeholder="Repository name" autocomplete="off" spellcheck="false" />
          <label for="ag-reporole" class="sr-only">Role</label>
          <select id="ag-reporole" v-model="repoRole" class="input">
            <option v-for="r in roles" :key="r" :value="r">{{ r }}</option>
          </select>
          <button type="submit" class="btn btn-primary" :disabled="busy || !repoName.trim()">Add</button>
        </form>
        <p v-if="!agent.data.repositories.length" class="box-empty">None: it can't work on any repository yet.</p>
        <ul v-else class="list">
          <li v-for="r in agent.data.repositories" :key="r.repository" class="box-row row">
            <Icon name="repo" class="muted" />
            <p class="grow"><RouterLink :to="repoLink({ owner: org, repo: r.repository })" class="strong">{{ r.repository }}</RouterLink></p>
            <template v-if="canManage">
              <label :for="`ag-rr-${r.repository}`" class="sr-only">Role on {{ r.repository }}</label>
              <select :id="`ag-rr-${r.repository}`" :value="r.role" class="input input-small" :disabled="busy" @change="setRepo(r.repository, ($event.target as HTMLSelectElement).value)">
                <option v-for="x in roles.includes(r.role) ? roles : [r.role, ...roles]" :key="x" :value="x">{{ x }}</option>
              </select>
              <button type="button" class="btn btn-small" :disabled="busy" :aria-label="`Remove ${r.repository} from the agent`" @click="removeRepo(r.repository)">Remove</button>
            </template>
            <span v-else class="small secondary">{{ r.role }}</span>
          </li>
        </ul>
        <p class="pad small secondary foot">It holds each role only as far as {{ mine ? "you do" : agent.data.on_behalf_of + " does" }}.</p>
      </section>

      <WorkloadTokens v-if="canManage" kind="agent" :scope-key="key" :list="tokens.list" :mint="tokens.mint" :revoke="tokens.revoke" />

      <section v-if="canManage" class="box danger" aria-labelledby="agd-h">
        <h2 id="agd-h" class="box-header h">Delete this agent</h2>
        <div class="pad stack-sm">
          <p class="small secondary">Its tokens stop working at once.</p>
          <p v-if="!deleting"><button type="button" class="btn" @click="deleting = true">Delete {{ agent.data.login }}…</button></p>
          <p v-else class="field-row">
            <button type="button" class="btn btn-danger" :disabled="busy" @click="remove">Delete agent</button>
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

.created {
  margin-left: auto;
  font-weight: normal;
}

.pad {
  padding: var(--space-4);
}

.note {
  margin: 0;
  border-bottom: var(--border-width) solid var(--color-border-subtle);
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

.stack-sm p,
.stack > p {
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
