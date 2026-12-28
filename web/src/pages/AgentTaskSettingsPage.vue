<script setup lang="ts">
// Settings › Agent tasks: the label that starts a task, and the agent it
// starts; whether tasks must run on Actions (require_actions); and the review
// agent, which reviews each pull request when it's ready (00470), and after
// new commits if asked (review_on_push, 00490). Adding the
// label to an issue asks the agent to work on it; taking it off cancels the
// task. For the repo's maintainers.
import { computed, reactive, ref, watch } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { useRepo } from "@/lib/repo";

const { ref: repoRef } = useRepo();
const path = computed(() => ({ owner: repoRef.value.owner, repo: repoRef.value.repo }));
const settings = useLoad(
  () => `${path.value.owner}/${path.value.repo}#agent-task-settings`,
  () => call(api.GET("/repos/{owner}/{repo}/agent-task-settings", { params: { path: path.value } })),
);
const form = reactive({ label: "", agent: "", requireActions: false, reviewAgent: "", reviewOnPush: false });
watch(
  () => settings.data,
  (s) =>
    s &&
    Object.assign(form, {
      label: s.label,
      agent: s.agent,
      requireActions: !!s.require_actions,
      reviewAgent: s.review_agent ?? "",
      reviewOnPush: !!s.review_on_push,
    }),
  { immediate: true },
);
const busy = ref(false);
const error = ref("");
const saved = ref(false);
async function save(off = false) {
  const review = { review_agent: form.reviewAgent.trim(), review_on_push: !!form.reviewAgent.trim() && form.reviewOnPush };
  const body = off
    ? { label: "", agent: "", require_actions: form.requireActions, ...review }
    : { label: form.label.trim(), agent: form.agent.trim(), require_actions: form.requireActions, ...review };
  if (body.label && !body.agent) return void (error.value = "Name the agent the label starts.");
  busy.value = true;
  error.value = "";
  saved.value = false;
  try {
    settings.data = await call(api.PUT("/repos/{owner}/{repo}/agent-task-settings", { params: { path: path.value }, body }));
    saved.value = true;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div class="stack">
    <div>
      <h2 class="h">Agent tasks</h2>
      <p class="secondary small intro">
        Adding this label to an issue asks the agent to work on it, as assigning the issue to the agent does; taking the label off cancels the task. Only people who may
        ask agents (the repo's writers) start one this way.
      </p>
    </div>
    <ErrorState v-if="settings.error" :error="settings.error" />
    <Loading v-else-if="!settings.data" />
    <form v-else class="box" aria-label="The label that starts a task" @submit.prevent="save()">
      <fieldset class="pad plain stack-sm" :disabled="busy">
        <div class="field-row">
          <div class="field grow">
            <label for="ats-label">Label</label>
            <input id="ats-label" v-model="form.label" class="input" maxlength="50" autocomplete="off" placeholder="agent" />
          </div>
          <div class="field grow">
            <label for="ats-agent">Agent</label>
            <input id="ats-agent" v-model="form.agent" class="input mono" autocomplete="off" spellcheck="false" placeholder="login" />
          </div>
        </div>
        <p class="small secondary">The label is matched without case. The agent must be one of the org's that may push here.</p>
        <div class="field">
          <label for="ats-review">Review agent</label>
          <input id="ats-review" v-model="form.reviewAgent" class="input mono" autocomplete="off" spellcheck="false" placeholder="reviewer" />
        </div>
        <p class="small secondary">
          Reviews each pull request when it's opened ready for review or marked ready, with comments; it never approves. You become the one who asks for those
          reviews. Empty for none. The repo needs the reviewer's workflow (<span class="mono">hagane-reviewer workflow</span>) on its default branch.
        </p>
        <label class="check">
          <input v-model="form.reviewOnPush" type="checkbox" :disabled="!form.reviewAgent.trim()" />
          <span>
            <strong>Review again after new commits</strong>
            <span class="small secondary block">
              Each push to a pull request that's ready for review starts another review, unless one is still waiting or running: that one reads the newest
              commits when it starts. Each review costs a model call.
            </span>
          </span>
        </label>
        <label class="check">
          <input v-model="form.requireActions" type="checkbox" />
          <span>
            <strong>Run tasks only on Actions</strong>
            <span class="small secondary block">
              A task none of the default branch's workflows takes (<span class="mono">on: agent_task</span>) fails at once, and agents can't claim tasks to run
              elsewhere. Without it, such a task waits a day for its agent to claim it.
            </span>
          </span>
        </label>
        <div class="field-row">
          <button type="submit" class="btn btn-primary">Save</button>
          <button v-if="settings.data.label" type="button" class="btn" @click="save(true)">Turn the label off</button>
          <span v-if="saved" class="small text-success" role="status">Saved.</span>
        </div>
        <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
      </fieldset>
    </form>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro {
  margin: var(--space-1) 0 0;
  max-width: 60ch;
}

.pad {
  padding: var(--space-3) var(--space-4);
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

.grow {
  flex: 1;
  min-width: 0;
}

.check {
  display: flex;
  align-items: flex-start;
  gap: var(--space-2);
}

.check input {
  margin-top: 3px;
}

.block {
  display: block;
}
</style>
