<script setup lang="ts">
// One agent task: what it was asked, by whom and how, where it works (its
// branch and pull request), its state and why, and, for those who may see
// it, what it cost per model. Whoever asked, the agent's human and the
// repo's maintainers cancel it while it hasn't ended.
import { computed, ref } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { dollars, open, reasonText, SOURCES, STATES } from "@/lib/agenttasks";
import { agentTaskLink, agentTasksLink, issueLink, ownerLink, param, pullLink, treeLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { useRepo } from "@/lib/repo";

const route = useRoute();
const { ref: repoRef, repo } = useRepo();
const number = computed(() => Number(param(route.params.number as string)));
const path = computed(() => ({ owner: repoRef.value.owner, repo: repoRef.value.repo, task_number: number.value }));
const task = useLoad(
  () => `${path.value.owner}/${path.value.repo}#task-${number.value}`,
  () => call(api.GET("/repos/{owner}/{repo}/agent-tasks/{task_number}", { params: { path: path.value } })),
);
const canWrite = computed(() => !!repo.data?.viewer_permissions?.includes("repo.agenttasks.write"));
const st = computed(() => (task.data ? STATES[task.data.state] : undefined));
const why = computed(() => (task.data?.reason ? reasonText(task.data.state, task.data.reason) : ""));
const lines = computed(() => (task.data?.usage ?? []).slice().sort((a, b) => b.cost - a.cost));

const confirming = ref(false);
const busy = ref(false);
const error = ref("");
async function cancel() {
  busy.value = true;
  error.value = "";
  try {
    task.data = await call(api.POST("/repos/{owner}/{repo}/agent-tasks/{task_number}/cancel", { params: { path: path.value } }));
    confirming.value = false;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div class="container page stack">
    <p><RouterLink :to="agentTasksLink(repoRef)" class="small"><Icon name="arrow-left" :size="12" /> Agent tasks</RouterLink></p>
    <ErrorState v-if="task.error" :error="task.error" />
    <Loading v-else-if="!task.data" />
    <template v-else>
      <header class="head">
        <h1 class="h1">Task #{{ task.data.number }}</h1>
        <span class="tag tag-outline" :class="st!.tone"><Icon :name="st!.icon" :size="12" />{{ st!.label }}</span>
        <span class="grow" />
        <template v-if="canWrite && open(task.data.state)">
          <button v-if="!confirming" type="button" class="btn btn-small" @click="confirming = true">Cancel task…</button>
          <template v-else>
            <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="cancel">Cancel it</button>
            <button type="button" class="btn btn-small" :disabled="busy" @click="confirming = false">Keep it</button>
          </template>
        </template>
      </header>
      <p v-if="error" class="text-danger" role="alert">{{ error }}</p>

      <p class="secondary">
        <RouterLink :to="ownerLink(task.data.requested_by)" class="strong">{{ task.data.requested_by }}</RouterLink> asked
        <span class="mono strong">{{ task.data.agent }}</span> {{ SOURCES[task.data.source] ?? "" }} <RelTime :at="task.data.created_at" />
        <template v-if="task.data.parent">, following up <RouterLink :to="agentTaskLink(repoRef, task.data.parent)">task #{{ task.data.parent }}</RouterLink></template>.
      </p>
      <p v-if="why" class="box pad" :class="{ 'text-attention': task.data.state === 'held' }" role="status">{{ why }}</p>

      <section class="box" aria-labelledby="at-what">
        <h2 id="at-what" class="box-header h">What it was asked</h2>
        <pre v-if="task.data.prompt" class="pad prompt">{{ task.data.prompt }}</pre>
        <p v-else class="box-empty">No prompt: it works from its issue.</p>
      </section>

      <section class="box" aria-labelledby="at-where">
        <h2 id="at-where" class="box-header h">Where it works</h2>
        <dl class="pad facts">
          <template v-if="task.data.issue">
            <dt>Issue</dt>
            <dd><RouterLink :to="issueLink(repoRef, task.data.issue)">#{{ task.data.issue }}</RouterLink></dd>
          </template>
          <template v-if="task.data.conversation_id">
            <dt>Chat</dt>
            <dd>
              <RouterLink :to="{ name: 'chat-conversation', params: { id: task.data.conversation_id } }">{{ task.data.issue ? "The issue's thread" : "Its thread" }}</RouterLink>
              <span class="secondary small">: the agent posts progress there, and takes instructions from who could have started it</span>
            </dd>
          </template>
          <dt>Branch</dt>
          <dd>
            <RouterLink :to="treeLink(repoRef, task.data.branch)" class="mono">{{ task.data.branch }}</RouterLink>
            <span class="secondary small"> from <span class="mono">{{ task.data.base }}</span>; only {{ task.data.agent }} writes it</span>
          </dd>
          <dt>Pull request</dt>
          <dd>
            <RouterLink v-if="task.data.pull_request" :to="pullLink(repoRef, task.data.pull_request)">#{{ task.data.pull_request }}</RouterLink>
            <span v-else class="secondary">None yet</span>
          </dd>
          <template v-if="task.data.runner">
            <dt>Runs on</dt>
            <dd>{{ task.data.runner === "actions" ? "Actions" : "An agent outside Hagane" }}<template v-if="task.data.started_at">, since <RelTime :at="task.data.started_at" /></template></dd>
          </template>
          <template v-if="task.data.finished_at">
            <dt>Ended</dt>
            <dd><RelTime :at="task.data.finished_at" /></dd>
          </template>
        </dl>
      </section>

      <section v-if="task.data.cost !== undefined" class="box" aria-labelledby="at-cost">
        <h2 id="at-cost" class="box-header h">
          Cost <span class="mono">{{ dollars(task.data.cost) }}</span>
          <span v-if="task.data.max_cost !== undefined" class="small secondary">of at most {{ dollars(task.data.max_cost) }}</span>
        </h2>
        <p v-if="!lines.length" class="box-empty">Nothing reported yet.</p>
        <table v-else class="table">
          <thead>
            <tr><th scope="col">Model</th><th scope="col" class="num">Input</th><th scope="col" class="num">Output</th><th scope="col" class="num">Cached</th><th scope="col" class="num">Cost</th></tr>
          </thead>
          <tbody>
            <tr v-for="u in lines" :key="u.model">
              <td class="mono">{{ u.model }}</td>
              <td class="num">{{ u.input_tokens.toLocaleString() }}</td>
              <td class="num">{{ u.output_tokens.toLocaleString() }}</td>
              <td class="num">{{ u.cached_tokens.toLocaleString() }}</td>
              <td class="num mono">{{ dollars(u.cost) }}</td>
            </tr>
          </tbody>
        </table>
        <p class="pad small secondary foot">As the agent reported it. Only whoever asked, the agent, its human and the org's owners see this.</p>
      </section>
    </template>
  </div>
</template>

<style scoped>
.head {
  display: flex;
  align-items: center;
  gap: var(--space-3);
}

.head .h1 {
  margin: 0;
}

.grow {
  flex: 1;
}

.h {
  display: flex;
  align-items: baseline;
  gap: var(--space-2);
  margin: 0;
  font-size: var(--font-size-base);
}

.pad {
  padding: var(--space-3) var(--space-4);
  margin: 0;
}

.prompt {
  white-space: pre-wrap;
  word-break: break-word;
  font-family: inherit;
}

.facts {
  display: grid;
  grid-template-columns: max-content 1fr;
  gap: var(--space-2) var(--space-4);
}

.facts dt {
  color: var(--color-fg-muted);
}

.facts dd {
  margin: 0;
}

.table {
  width: 100%;
  border-collapse: collapse;
}

.table th,
.table td {
  padding: var(--space-2) var(--space-4);
  border-top: var(--border-width) solid var(--color-border-subtle);
  text-align: left;
}

.num {
  text-align: right;
}

.table .num {
  text-align: right;
}

.foot {
  border-top: var(--border-width) solid var(--color-border-subtle);
}
</style>
