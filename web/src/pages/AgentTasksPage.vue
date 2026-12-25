<script setup lang="ts">
// A repo's agent tasks (docs/design/agent-tasks.md): what its agents were
// asked to do, newest first, by state; and, for the repo's writers, asking
// one. Tasks also start from assigning an issue to an agent, mentioning one
// in a comment, or the repo's label (Settings › Agent tasks).
import { computed, reactive, ref } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import type { AgentTask } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { dollars, SOURCES, STATES, type TaskState } from "@/lib/agenttasks";
import { agentTaskLink, agentTasksLink, issueLink, param } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { useRepo } from "@/lib/repo";
import { session } from "@/lib/session";

const route = useRoute();
const router = useRouter();
const { ref: repoRef, repo } = useRepo();
const path = computed(() => ({ owner: repoRef.value.owner, repo: repoRef.value.repo }));
const state = computed(() => param(route.query.state as string | undefined) as TaskState | "");
const canAsk = computed(() => session.user?.kind === "user" && !!repo.data?.viewer_permissions?.includes("repo.agenttasks.write"));
const filters: { key: TaskState | ""; label: string }[] = [
  { key: "", label: "All" },
  { key: "running", label: "Running" },
  { key: "queued", label: "Queued" },
  { key: "held", label: "Held" },
  { key: "succeeded", label: "Succeeded" },
  { key: "failed", label: "Failed" },
  { key: "cancelled", label: "Cancelled" },
];

const more = ref<AgentTask[]>([]);
const next = ref<string | null>(null);
const tasks = useLoad(
  () => `${path.value.owner}/${path.value.repo}#tasks?${state.value}`,
  async () => {
    const page = await call(api.GET("/repos/{owner}/{repo}/agent-tasks", { params: { path: path.value, query: state.value ? { state: state.value } : {} } }));
    more.value = [];
    next.value = page.next_cursor ?? null;
    return page;
  },
);
const items = computed(() => [...(tasks.data?.items ?? []), ...more.value]);
const loadingMore = ref(false);
async function loadMore() {
  if (!next.value) return;
  loadingMore.value = true;
  try {
    const page = await call(api.GET("/repos/{owner}/{repo}/agent-tasks", { params: { path: path.value, query: { ...(state.value ? { state: state.value } : {}), cursor: next.value } } }));
    more.value.push(...page.items);
    next.value = page.next_cursor ?? null;
  } finally {
    loadingMore.value = false;
  }
}

const asking = ref(false);
const form = reactive({ agent: "", prompt: "", issue: "", base: "" });
const busy = ref(false);
const error = ref("");
async function ask() {
  const issue = form.issue.trim().replace(/^#/, "");
  if (!form.agent.trim()) return void (error.value = "Name the agent, by login.");
  if (!form.prompt.trim() && !issue) return void (error.value = "Say what to do, or give an issue.");
  if (issue && !/^\d+$/.test(issue)) return void (error.value = "The issue is a number.");
  busy.value = true;
  error.value = "";
  try {
    const t = await call(
      api.POST("/repos/{owner}/{repo}/agent-tasks", {
        params: { path: path.value },
        body: {
          agent: form.agent.trim(),
          ...(form.prompt.trim() ? { prompt: form.prompt.trim() } : {}),
          ...(issue ? { issue: Number(issue) } : {}),
          ...(form.base.trim() ? { base: form.base.trim() } : {}),
        },
      }),
    );
    await router.push(agentTaskLink(repoRef.value, t.number));
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div class="container page stack">
    <div class="bar">
      <div>
        <h1 class="h1">Agent tasks</h1>
        <p class="secondary small intro">
          Work asked of the org's agents, each on its own branch <span class="mono">agent/&lt;login&gt;/&lt;number&gt;</span>. Assign an issue to an agent, or mention one
          in a comment, to start one too.
        </p>
      </div>
      <button v-if="canAsk && !asking" type="button" class="btn btn-primary btn-small" @click="asking = true"><Icon name="plus" />Ask an agent</button>
    </div>

    <form v-if="asking" class="box" aria-label="Ask an agent" @submit.prevent="ask">
      <fieldset class="pad plain stack-sm" :disabled="busy">
        <div class="field-row">
          <div class="field grow">
            <label for="at-agent">Agent</label>
            <input id="at-agent" v-model="form.agent" class="input mono" required autocomplete="off" spellcheck="false" placeholder="login" />
          </div>
          <div class="field">
            <label for="at-issue">Issue <span class="secondary">(optional)</span></label>
            <input id="at-issue" v-model="form.issue" class="input mono" inputmode="numeric" autocomplete="off" placeholder="#12" />
          </div>
          <div class="field">
            <label for="at-base">Base branch <span class="secondary">(optional)</span></label>
            <input id="at-base" v-model="form.base" class="input mono" autocomplete="off" spellcheck="false" :placeholder="repo.data?.default_branch ?? 'main'" />
          </div>
        </div>
        <div class="field">
          <label for="at-prompt">What to do</label>
          <textarea id="at-prompt" v-model="form.prompt" class="input" rows="5" maxlength="65536" placeholder="An issue's title and body are its prompt when you give only the issue." />
        </div>
        <p class="small secondary">The agent must be one of the org's that may push here. It acts for its own human, never for you.</p>
        <div class="field-row">
          <button type="submit" class="btn btn-primary">Ask</button>
          <button type="button" class="btn" @click="asking = false">Cancel</button>
        </div>
        <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
      </fieldset>
    </form>

    <nav class="filters" aria-label="By state">
      <RouterLink
        v-for="f in filters"
        :key="f.key"
        :to="agentTasksLink(repoRef, f.key ? { state: f.key } : {})"
        class="btn btn-small"
        :class="{ 'btn-selected': state === f.key }"
        :aria-current="state === f.key ? 'page' : undefined"
        >{{ f.label }}</RouterLink
      >
    </nav>

    <section class="box" aria-label="Tasks">
      <ErrorState v-if="tasks.error" :error="tasks.error" />
      <Loading v-else-if="!tasks.data" />
      <p v-else-if="!items.length" class="box-empty">{{ state ? "No tasks in this state." : "No agent tasks yet." }}</p>
      <ul v-else class="list">
        <li v-for="t in items" :key="t.id" class="box-row row">
          <Icon :name="STATES[t.state].icon" :class="STATES[t.state].tone" :title="STATES[t.state].label" />
          <div class="grow">
            <p class="ellipsis">
              <RouterLink :to="agentTaskLink(repoRef, t.number)" class="strong">{{ t.prompt.split("\n")[0] || `Task #${t.number}` }}</RouterLink>
            </p>
            <p class="small secondary">
              #{{ t.number }} · <span class="mono">{{ t.agent }}</span>, asked by {{ t.requested_by }} {{ SOURCES[t.source] ?? "" }}
              <template v-if="t.issue"> · <RouterLink :to="issueLink(repoRef, t.issue)">#{{ t.issue }}</RouterLink></template>
              · <RelTime :at="t.created_at" />
            </p>
          </div>
          <span class="small" :class="STATES[t.state].tone">{{ STATES[t.state].label }}</span>
          <span v-if="t.cost !== undefined" class="small secondary mono" title="Reported cost">{{ dollars(t.cost) }}</span>
        </li>
      </ul>
      <p v-if="next" class="pad"><button type="button" class="btn btn-small" :disabled="loadingMore" @click="loadMore">Load more</button></p>
    </section>
  </div>
</template>

<style scoped>
.bar {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: var(--space-3);
}

.intro {
  margin: var(--space-1) 0 0;
  max-width: 70ch;
}

.filters {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-2);
}

.pad {
  padding: var(--space-3) var(--space-4);
  margin: 0;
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
</style>
