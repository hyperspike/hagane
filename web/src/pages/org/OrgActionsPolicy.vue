<script setup lang="ts">
// Org settings › Actions policy: which repo of the org holds the file that
// loosens Actions (agents' token writes, OIDC, secrets and variables, fork
// approval), whether that file counts now, and if not, why not; and the
// secrets and variables it grants agent runs.
import { ref, watch } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import { repoLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { useOrg } from "@/lib/org";

const { login, can } = useOrg();
const policy = useLoad(login, () => call(api.GET("/orgs/{org}/actions/policy", { params: { path: { org: login.value } } })));
const repo = ref("");
watch(() => policy.data, (p) => p && (repo.value = p.repository ?? ""), { immediate: true });
const state = ref({ busy: false, error: "", saved: false });
async function save(name: string) {
  state.value = { busy: true, error: "", saved: false };
  try {
    policy.data = await call(api.PUT("/orgs/{org}/actions/policy", { params: { path: { org: login.value } }, body: { repository: name.trim() } }));
    state.value.saved = true;
  } catch (e) {
    state.value.error = failure(e);
  } finally {
    state.value.busy = false;
  }
}
</script>

<template>
  <div class="stack">
    <ErrorState v-if="policy.error" :error="policy.error" />
    <Loading v-else-if="!policy.data" />
    <template v-else>
      <section class="box" aria-labelledby="ap-s-h">
        <h2 id="ap-s-h" class="box-header h">Actions policy</h2>
        <div class="pad stack-sm">
          <p class="small secondary">
            Rulesets only tighten Actions. What loosens it (agents' jobs writing, asking for OIDC tokens or getting secrets and variables, fork pull requests'
            runs going unapproved) is set
            only in <span class="mono">{{ policy.data.path }}</span> on the default branch of the org's policy repo, so every change to it is a reviewed pull
            request.
          </p>
          <p v-if="policy.data.active" class="text-success" role="status">
            In force: {{ policy.data.policies ?? 0 }} {{ policy.data.policies === 1 ? "entry" : "entries" }} in
            <RouterLink :to="repoLink({ owner: login, repo: policy.data.repository ?? '' })" class="mono">{{ login }}/{{ policy.data.repository }}</RouterLink
            >.
          </p>
          <div v-else class="box flash stack-xs" role="status">
            <p><strong>Nothing loosens.</strong> Actions keeps its defaults in every repository.</p>
            <p v-if="policy.data.problem" class="small">{{ policy.data.problem }}</p>
            <p v-if="policy.data.problem?.includes(`isn't guarded`)" class="small">Ask an enterprise admin to set up that ruleset: the org's own rulesets don't count.</p>
          </div>
          <p class="small secondary">
            The file counts only while an active enterprise ruleset guards the policy repo's default branch, with no bypass actors and a pull request rule needing
            an approval and a code owner's review, and CODEOWNERS names an owner of the file. Only an enterprise admin can set up that ruleset; the repo's and the
            org's own rulesets don't count. A mistake anywhere in the file voids all of it.
          </p>
        </div>
      </section>

      <section v-if="policy.data.active" class="box" aria-labelledby="ap-g-h">
        <h2 id="ap-g-h" class="box-header h">Secrets and variables for agents</h2>
        <div class="pad stack-sm">
          <p v-if="!policy.data.agent_inputs?.length" class="secondary">None. Agents' runs get no secrets or variables.</p>
          <template v-else>
            <p class="small secondary">Agents' runs get these, and no others. A run gets one only where every entry that applies grants it.</p>
            <div class="table-wrap">
            <table class="table small">
              <thead>
                <tr>
                  <th scope="col">Name</th>
                  <th scope="col">Repositories</th>
                  <th scope="col">Refs</th>
                  <th scope="col">Agents</th>
                  <th scope="col">Workflows</th>
                  <th scope="col">Environments</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="(g, i) in policy.data.agent_inputs" :key="i">
                  <td>
                    <span class="mono">{{ g.name }}</span> <span class="secondary">{{ g.kind }}</span>
                  </td>
                  <td class="mono">{{ g.repositories.join(", ") }}</td>
                  <td class="mono">{{ g.refs.join(", ") }}</td>
                  <td class="mono">{{ g.agents.join(", ") || "any" }}</td>
                  <td class="mono">{{ g.workflows.join(", ") || "any" }}</td>
                  <td class="mono">{{ g.environments.join(", ") || "every job" }}</td>
                </tr>
              </tbody>
            </table>
            </div>
          </template>
        </div>
      </section>

      <section class="box" aria-labelledby="ap-r-h">
        <h2 id="ap-r-h" class="box-header h">Policy repo</h2>
        <form v-if="can('org.rulesets.write')" class="pad stack-sm" @submit.prevent="save(repo)">
          <div class="field">
            <label for="ap-repo">Repository</label>
            <div class="repo-row">
              <span class="mono secondary">{{ login }}/</span>
              <input id="ap-repo" v-model="repo" class="input mono" autocomplete="off" spellcheck="false" placeholder="policy" />
            </div>
            <p class="help small secondary">A repository of this organization, by name.</p>
          </div>
          <div class="form-actions">
            <button type="submit" class="btn btn-primary" :disabled="state.busy || !repo.trim() || repo.trim() === (policy.data.repository ?? '')">Save</button>
            <button v-if="policy.data.repository" type="button" class="btn" :disabled="state.busy" @click="save('')">Remove</button>
            <span v-if="state.saved" class="small text-success" role="status">Saved.</span>
          </div>
          <p v-if="state.error" class="text-danger" role="alert">{{ state.error }}</p>
        </form>
        <div v-else class="pad">
          <p v-if="policy.data.repository" class="secondary">
            <RouterLink :to="repoLink({ owner: login, repo: policy.data.repository })" class="mono">{{ login }}/{{ policy.data.repository }}</RouterLink>. Its
            owners change which repo it is.
          </p>
          <p v-else class="secondary">None. Its owners name one.</p>
        </div>
      </section>

      <section class="box" aria-labelledby="ap-f-h">
        <h2 id="ap-f-h" class="box-header h">The file</h2>
        <div class="pad stack-sm">
          <p class="small secondary">
            Each entry names repositories and refs by pattern (both default to every one) and what to allow there. Where entries overlap they combine most
            restrictively, and a ruleset's approval setting tightens them further. Agents' runs get no secret or variable the file doesn't name; a grant can be
            narrowed to agents, workflows and environments, and an environment's protection still applies.
          </p>
          <pre class="mono small example">
policies:
  - repositories: [widgets, "svc-*"]
    refs: [~DEFAULT_BRANCH, "release/*"]
    agent_oidc: true
    agent_token_permissions: {contents: write}
    agent_approval: paths
    agent_approval_paths: ["infra/**"]
    fork_approval: first_time
    agent_secrets:
      - name: ANTHROPIC_API_KEY
        agents: [reviewer]
        workflows: [.github/workflows/hagane-reviewer.yml]
        environments: [review]
    agent_variables:
      - name: REVIEWER_MODEL</pre
          >
        </div>
      </section>
    </template>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.pad {
  padding: var(--space-4);
}

.pad p {
  margin: 0;
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.stack-xs {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
}

.flash {
  padding: var(--space-2) var(--space-3);
}

.repo-row {
  display: flex;
  align-items: center;
  gap: var(--space-1);
}

.table-wrap {
  overflow-x: auto;
}

.table {
  width: 100%;
  border-collapse: collapse;
}

.table th,
.table td {
  padding: var(--space-1) var(--space-2);
  text-align: left;
  vertical-align: top;
  border-bottom: 1px solid var(--color-border-default);
}

.example {
  margin: 0;
  padding: var(--space-3);
  overflow-x: auto;
  background: var(--color-surface-inset);
  border-radius: var(--radius-default);
}
</style>
