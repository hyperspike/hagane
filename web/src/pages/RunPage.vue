<script setup lang="ts">
// One workflow run: what ran it and how it went, its jobs (and what each
// waits on, drawn as a graph), and the chosen job's log. Until it finishes
// it's read again every few seconds. Writers can cancel it, or run it (or
// only its failed jobs) again.
import { computed, onBeforeUnmount, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import type { WorkflowJob, WorkflowRun } from "@/api/types";
import JobLog from "@/components/actions/JobLog.vue";
import PipelineGraph from "@/components/actions/PipelineGraph.vue";
import RunArtifacts from "@/components/actions/RunArtifacts.vue";
import RunSummaries from "@/components/actions/RunSummaries.vue";
import Avatar from "@/components/Avatar.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { LOCKFILE_HINT, duration, eventWords, finished, jobTree, lockfileError, refWords, statusClass, statusIcon, statusWords, workflowFile } from "@/lib/actions";
import { actionsLink, commitLink, param, pullLink, runLink, treeLink } from "@/lib/links";
import { ApiError, call } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { useRepo } from "@/lib/repo";

const route = useRoute();
const router = useRouter();
const { ref: repoRef, repo } = useRepo();
const number = computed(() => Number(param(route.params.number)));
const path = computed(() => ({ ...repoRef.value, run_number: number.value }));

const run = ref<WorkflowRun | null>(null);
const jobs = ref<WorkflowJob[]>([]);
const error = ref<ApiError | null>(null);
const asApiError = (e: unknown) => (e instanceof ApiError ? e : new ApiError(0, { title: "Error", detail: e instanceof Error ? e.message : String(e) }));
let timer: ReturnType<typeof setTimeout> | undefined;
let gen = 0;
async function load(g = gen) {
  clearTimeout(timer);
  try {
    const [r, j] = await Promise.all([
      call(api.GET("/repos/{owner}/{repo}/actions/runs/{run_number}", { params: { path: path.value } })),
      call(api.GET("/repos/{owner}/{repo}/actions/runs/{run_number}/jobs", { params: { path: path.value } })),
    ]);
    if (g !== gen) return;
    run.value = r;
    jobs.value = j.items;
    error.value = null;
  } catch (e) {
    if (g !== gen) return;
    error.value = asApiError(e);
  }
  if (g === gen && (!run.value || !finished(run.value.status) || jobs.value.some((x) => !finished(x.status)))) timer = setTimeout(() => void load(g), 4000);
}
watch(
  path,
  () => {
    gen++;
    run.value = null;
    jobs.value = [];
    void load(gen);
  },
  { immediate: true },
);
onBeforeUnmount(() => {
  clearTimeout(timer);
  gen++;
});

// The job shown: ?job=, else the first that failed, is running, or ran.
const job = computed(() => {
  const want = Number(route.query.job);
  // A job that calls a workflow has no log: one it called says more, unless the call itself failed.
  const own = jobs.value.filter((j) => !j.uses || j.error);
  return (
    jobs.value.find((j) => j.id === want) ??
    own.find((j) => j.status === "failure") ??
    own.find((j) => j.status === "running") ??
    own.find((j) => j.attempt > 0) ??
    jobs.value[0]
  );
});
const tree = computed(() => jobTree(jobs.value));
// The graph says more than the list once there's more than one key.
const graphed = computed(() => new Set(jobs.value.filter((j) => !j.parent_id).map((j) => j.key)).size > 1);
const called = computed(() => jobs.value.filter((j) => j.parent_id === job.value?.id));
const attempt = ref(0);
watch(
  () => `${job.value?.id}#${job.value?.attempt}`,
  () => (attempt.value = job.value?.attempt ?? 0),
  { immediate: true },
);

const can = computed(() => !!repo.data?.viewer_permissions?.includes("repo.actions.write"));
const busy = ref(false);
const actError = ref("");
async function act(what: "cancel" | "rerun" | "rerun-failed") {
  busy.value = true;
  actError.value = "";
  try {
    const opts = { params: { path: path.value } };
    if (what === "cancel") await call(api.POST("/repos/{owner}/{repo}/actions/runs/{run_number}/cancel", opts));
    else if (what === "rerun") await call(api.POST("/repos/{owner}/{repo}/actions/runs/{run_number}/rerun", opts));
    else await call(api.POST("/repos/{owner}/{repo}/actions/runs/{run_number}/rerun-failed-jobs", opts));
    if (what !== "cancel") void router.replace({ query: {} });
    await load();
  } catch (e) {
    actError.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const trustWords: Record<string, string> = {
  trusted: "",
  default: "From pull_request_target: the default branch's workflows, with secrets.",
  fork: "From a fork: no secrets, a read-only token.",
  untrusted: "From a fork by someone not trusted here: its base's workflows, no secrets, a read-only token, once approved.",
  agent: "From a bot or agent: the default branch's workflows, no secrets, a read-only token, agent runners only.",
};

// A job deploying to a protected environment waits for one of its
// reviewers; the server says whether you're one.
const waiting = computed(() => jobs.value.filter((j) => j.deployment_id && j.deployment_state === "waiting"));
const reviewComment = ref("");
async function review(j: WorkflowJob, state: "approved" | "rejected") {
  busy.value = true;
  actError.value = "";
  try {
    const body = reviewComment.value.trim() ? { state, comment: reviewComment.value.trim() } : { state };
    await call(api.POST("/repos/{owner}/{repo}/deployments/{deployment_id}/review", { params: { path: { ...repoRef.value, deployment_id: j.deployment_id! } }, body }));
    reviewComment.value = "";
    await load();
  } catch (e) {
    actError.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const deploymentWords: Record<string, string> = {
  waiting: "waiting for its protection rules",
  approved: "approved",
  rejected: "rejected",
  running: "deploying",
  success: "deployed",
  failure: "failed",
  cancelled: "cancelled",
  error: "errored",
  inactive: "replaced by a later deployment",
};

// A fork pull request's run from someone not trusted here waits for a writer.
const canApprove = computed(() => !!repo.data?.viewer_permissions?.includes("repo.actions.approve"));
async function decide(what: "approve" | "always" | "deny") {
  busy.value = true;
  actError.value = "";
  try {
    const opts = { params: { path: path.value } };
    if (what === "deny") await call(api.POST("/repos/{owner}/{repo}/actions/runs/{run_number}/deny", opts));
    else await call(api.POST("/repos/{owner}/{repo}/actions/runs/{run_number}/approve", { ...opts, body: { always: what === "always" } }));
    await load();
  } catch (e) {
    actError.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div class="container page stack">
    <p class="back"><RouterLink :to="actionsLink(repoRef)" class="small"><Icon name="arrow-left" :size="12" /> Workflow runs</RouterLink></p>
    <ErrorState v-if="error && !run" :error="error" />
    <Loading v-else-if="!run" />
    <template v-else>
      <header class="head">
        <Icon :name="statusIcon[run.status]" :class="statusClass[run.status]" :size="24" />
        <div class="grow">
          <h2 class="h">
            {{ run.name || workflowFile(run.workflow) }} <span class="secondary">#{{ run.number }}</span>
          </h2>
          <p class="small secondary meta">
            <strong>{{ statusWords[run.status] }}</strong>
            <template v-if="run.attempt > 1"> · attempt {{ run.attempt }}</template>
            · {{ eventWords(run.event) }}{{ " " }}
            <template v-if="refWords(run.ref).pull"><RouterLink :to="pullLink(repoRef, refWords(run.ref).pull!)">{{ refWords(run.ref).text }}</RouterLink></template>
            <template v-else-if="refWords(run.ref).branch"><RouterLink :to="treeLink(repoRef, refWords(run.ref).branch!)" class="mono">{{ refWords(run.ref).text }}</RouterLink></template>
            <template v-else><span class="mono">{{ refWords(run.ref).text }}</span></template>
            · <RouterLink :to="commitLink(repoRef, run.sha)" class="mono">{{ run.sha.slice(0, 7) }}</RouterLink>
            <template v-if="run.actor"> · <Avatar :name="run.actor.login" :src="run.actor.avatar_url" :size="14" /> {{ run.actor.login }}</template>
            · <RelTime :at="run.created_at" />
            <template v-if="run.started_at"> · <Icon name="clock" :size="12" /> {{ duration(run.started_at, run.finished_at) }}</template>
          </p>
          <p class="small secondary meta"><span class="mono">{{ run.workflow }}</span><template v-if="trustWords[run.trust]"> · {{ trustWords[run.trust] }}</template></p>
        </div>
        <div v-if="can && run.status !== 'waiting'" class="acts">
          <button v-if="!finished(run.status)" type="button" class="btn" :disabled="busy" @click="act('cancel')"><Icon name="stop" />Cancel run</button>
          <template v-else>
            <button v-if="run.status === 'failure' || run.status === 'cancelled'" type="button" class="btn" :disabled="busy" @click="act('rerun-failed')">
              <Icon name="sync" />Re-run failed jobs
            </button>
            <button type="button" class="btn" :disabled="busy" @click="act('rerun')"><Icon name="sync" />Re-run all jobs</button>
          </template>
        </div>
      </header>
      <section v-if="run.status === 'waiting'" class="box approval" aria-labelledby="rp-ap-h">
        <h3 id="rp-ap-h" class="box-header hh"><Icon name="shield" /> This run waits for approval</h3>
        <div class="apad stack-sm">
          <p class="small">
            <template v-if="run.trust === 'agent'"
              >It's an agent's run<template v-if="run.actor"> by <strong>{{ run.actor.login }}</strong></template>, and this branch's Actions policy has agents' runs wait
              for approval. It runs the default branch's workflows with no secrets; look at what it changed before you approve.</template
            >
            <template v-else>
            It's from a fork's pull request<template v-if="run.actor"> by <strong>{{ run.actor.login }}</strong></template>, who isn't trusted in this repository yet. Its
            workflows are this repository's, not the fork's, and it gets no secrets and a read-only token; read the pull request's changes before you approve.
          </template>
          </p>
          <div v-if="canApprove" class="field-row">
            <button type="button" class="btn btn-primary" :disabled="busy" @click="decide('approve')"><Icon name="check" />Approve and run</button>
            <button v-if="run.actor && run.trust !== 'agent'" type="button" class="btn" :disabled="busy" @click="decide('always')"><Icon name="check" />Approve, and always trust {{ run.actor.login }}</button>
            <button type="button" class="btn btn-danger" :disabled="busy" @click="decide('deny')"><Icon name="x" />Don't run</button>
          </div>
          <p v-else class="small secondary">Someone who can write to this repository has to approve it.</p>
        </div>
      </section>
      <p v-else-if="run.approval" class="small secondary decided">
        <Icon :name="run.approval === 'approved' ? 'check' : 'x'" :class="run.approval === 'approved' ? 'text-success' : 'text-danger'" :size="12" />
        {{ run.approval === "approved" ? "Approved to run" : "Not approved to run" }}<template v-if="run.approval_by"> by {{ run.approval_by.login }}</template
        ><template v-if="run.approval_at">{{ " " }}<RelTime :at="run.approval_at" /></template>.
      </p>
      <p v-if="actError" class="text-danger" role="alert">{{ actError }}</p>
      <div v-if="run.error" class="box flash text-danger" role="alert">
        <p class="errtext"><Icon name="alert" /> This workflow couldn't run: {{ run.error }}</p>
        <p v-if="lockfileError(run.error)" class="small secondary lockhint">{{ LOCKFILE_HINT }}</p>
      </div>
      <section v-if="waiting.length" class="box review" aria-labelledby="rv-h">
        <h3 id="rv-h" class="box-header hh"><Icon name="shield-lock" /> Waiting for review</h3>
        <div class="pad stack-sm">
          <p class="small secondary">
            These jobs deploy to protected environments, and run once each environment's protection passes: one of its reviewers approves, its wait timer runs out,
            and its protection rules approve. Until then they get none of its secrets.
          </p>
          <ul class="called">
            <li v-for="j in waiting" :key="j.id" class="waitrow">
              <Icon name="rocket" />
              <span class="grow"><RouterLink :to="runLink(repoRef, run.number, j.id)" replace>{{ j.name }}</RouterLink> deploys to <strong>{{ j.environment }}</strong></span>
              <button type="button" class="btn btn-small btn-primary" :disabled="busy" @click="review(j, 'approved')"><Icon name="check" />Approve</button>
              <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="review(j, 'rejected')"><Icon name="x" />Reject</button>
            </li>
          </ul>
          <label for="rv-c" class="sr-only">Comment</label>
          <input id="rv-c" v-model="reviewComment" class="input" maxlength="2000" placeholder="A comment for the record (optional)" />
        </div>
      </section>

      <PipelineGraph v-if="graphed" :repo="repoRef" :run="run.number" :jobs="jobs" :selected="job?.id" />
      <div class="body">
        <nav class="box jobs" aria-label="Jobs">
          <h3 class="box-header hh">Jobs</h3>
          <p v-if="!jobs.length" class="pad small secondary">No jobs.</p>
          <RouterLink
            v-for="{ job: j, depth, label } in tree"
            :key="j.id"
            :to="runLink(repoRef, run.number, j.id)"
            replace
            class="job link-plain"
            :style="{ '--depth': depth }"
            :class="{ on: job?.id === j.id }"
            :aria-current="job?.id === j.id ? 'true' : undefined"
          >
            <Icon :name="statusIcon[j.status]" :class="statusClass[j.status]" :size="14" :aria-label="statusWords[j.status]" role="img" />
            <span class="grow ellipsis" :title="j.name">{{ label }}</span>
            <span v-if="!j.uses" class="small secondary">{{ duration(j.started_at, j.finished_at) }}</span>
          </RouterLink>
        </nav>
        <div v-if="job" class="box log">
          <div class="box-header loghead">
            <h3 class="hh grow">
              {{ job.name }}
              <span class="small secondary normal">
                {{ statusWords[job.status] }}<template v-if="job.needs.length"> · needs {{ job.needs.join(", ") }}</template>
                <template v-if="job.environment"> · deploys to <strong>{{ job.environment }}</strong><template v-if="job.deployment_state"> ({{ deploymentWords[job.deployment_state] }})</template></template>
                <template v-if="job.uses"> · calls <span class="mono">{{ job.uses }}</span></template>
                <template v-else> · runs on <span class="mono">{{ job.runs_on.join(", ") }}</span></template>
                <template v-if="job.secrets?.length"> · given secrets <span class="mono">{{ job.secrets.join(", ") }}</span></template>
              </span>
            </h3>
            <template v-if="job.attempt > 1 && !job.uses">
              <label :for="`rl-att`" class="sr-only">Attempt</label>
              <select id="rl-att" v-model.number="attempt" class="input small att">
                <option v-for="a in job.attempt" :key="a" :value="a">Attempt {{ a }}{{ a === job.attempt ? " (latest)" : "" }}</option>
              </select>
            </template>
          </div>
          <div v-if="job.uses" class="callpad">
            <p v-if="job.error" class="text-danger errtext" role="alert"><Icon name="alert" /> {{ job.error }}</p>
            <p v-if="job.error && lockfileError(job.error)" class="small secondary lockhint">{{ LOCKFILE_HINT }}</p>
            <template v-if="called.length">
              <p class="small secondary">Its jobs are the called workflow's:</p>
              <ul class="called">
                <li v-for="c in called" :key="c.id">
                  <Icon :name="statusIcon[c.status]" :class="statusClass[c.status]" :size="14" :aria-label="statusWords[c.status]" role="img" />{{ " " }}
                  <RouterLink :to="runLink(repoRef, run.number, c.id)" replace>{{ c.name }}</RouterLink>
                </li>
              </ul>
            </template>
            <p v-else-if="!job.error" class="small secondary">
              {{ finished(job.status) ? "The workflow it calls wasn't run." : "The workflow it calls is read once what this job needs has finished." }}
            </p>
          </div>
          <template v-else>
            <p v-if="job.error" class="callpad text-danger errtext" role="alert"><Icon name="alert" /> {{ job.error }}</p>
            <JobLog :repo="repoRef" :job="job" :attempt="attempt" />
          </template>
        </div>
      </div>
      <RunSummaries :repo="repoRef" :run="run.number" :state="`${run.attempt} ${jobs.map((j) => j.status).join()}`" />
      <RunArtifacts :repo="repoRef" :run="run.number" :jobs="jobs" :can-delete="can" />
    </template>
  </div>
</template>

<style scoped>
.errtext {
  white-space: pre-line;
}
.lockhint {
  margin-top: var(--space-2);
}
.review .pad {
  padding: var(--space-3) var(--space-4);
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.waitrow {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.back {
  margin: 0;
}

.head {
  display: flex;
  align-items: flex-start;
  gap: var(--space-3);
}

.head > :first-child {
  margin-top: 4px;
}

.grow {
  flex: 1;
  min-width: 0;
}

.h {
  margin: 0;
  font-size: var(--font-size-h2);
  font-weight: normal;
}

.meta {
  margin: var(--space-1) 0 0;
}

.acts {
  display: flex;
  gap: var(--space-2);
}

.apad {
  padding: var(--space-3) var(--space-4);
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.stack-sm p,
.decided {
  margin: 0;
}

.flash {
  margin: 0;
  padding: var(--space-2) var(--space-3);
}

.body {
  display: grid;
  grid-template-columns: 240px minmax(0, 1fr);
  align-items: start;
  gap: var(--space-4);
}

.hh {
  margin: 0;
  font-size: var(--font-size-base);
}

.normal {
  font-weight: normal;
}

.pad {
  margin: 0;
  padding: var(--space-3);
}

.job {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  padding: var(--space-2) var(--space-3);
  padding-left: calc(var(--space-3) + var(--depth, 0) * var(--space-4));
  border-left: 2px solid transparent;
}

.job + .job {
  border-top: var(--border-width) solid var(--color-border-subtle);
}

.job:hover {
  background: var(--color-surface-inset);
}

.job.on {
  border-left-color: var(--color-accent-border);
  background: var(--color-surface-inset);
  font-weight: var(--font-weight-semibold);
}

.loghead {
  display: flex;
  align-items: center;
  gap: var(--space-3);
}

.callpad {
  padding: var(--space-3) var(--space-4);
}

.callpad p {
  margin: 0 0 var(--space-2);
}

.called {
  margin: 0;
  padding: 0;
  list-style: none;
}

.called li {
  padding: var(--space-1) 0;
}

.att {
  width: auto;
}

.log {
  overflow: hidden;
}

:deep(.running) {
  animation: pulse 1.2s ease-in-out infinite;
}

@keyframes pulse {
  50% {
    opacity: 0.35;
  }
}

@media (prefers-reduced-motion: reduce) {
  :deep(.running) {
    animation: none;
  }
}

@media (max-width: 767.98px) {
  .body {
    grid-template-columns: 1fr;
  }
}
</style>
