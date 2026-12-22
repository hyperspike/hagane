<script setup lang="ts">
// One workflow of the default branch: where it lives, whether it's on, its
// schedules, why it doesn't parse (when it doesn't), and the "Run workflow"
// form for one with a workflow_dispatch trigger.
import { computed, reactive, ref, watch } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import Icon from "@/components/Icon.vue";
import RelTime from "@/components/RelTime.vue";
import { blobLink, type RepoRef } from "@/lib/links";
import { done, failure } from "@/lib/mutate";
import { ApiError } from "@/lib/load";
import { body, cronWords, initial, problems, type InputValue } from "@/lib/workflows";

type Workflow = components["schemas"]["Workflow"];
const props = defineProps<{ repo: RepoRef; workflow: Workflow; defaultBranch: string; canWrite: boolean }>();
const emit = defineEmits<{ changed: []; dispatched: [] }>();

const wf = computed(() => props.workflow);
const path = computed(() => ({ ...props.repo, workflow: wf.value.file }));
const inputs = computed(() => wf.value.dispatch?.inputs ?? []);

// Enable and disable.
const busy = ref(false);
const error = ref("");
async function toggle() {
  const off = wf.value.state === "active";
  if (off && !confirm(`Disable ${wf.value.name}? Nothing runs it, not pushes, schedules or Run workflow, until it's enabled again.`)) return;
  busy.value = true;
  error.value = "";
  try {
    if (off) await done(api.PUT("/repos/{owner}/{repo}/actions/workflows/{workflow}/disable", { params: { path: path.value } }));
    else await done(api.PUT("/repos/{owner}/{repo}/actions/workflows/{workflow}/enable", { params: { path: path.value } }));
    emit("changed");
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}

// Run workflow.
const open = ref(false);
const form = reactive({ ref: "", values: {} as Record<string, InputValue> });
const fieldErrors = ref<Record<string, string>>({});
const started = ref("");
function reset() {
  form.ref = props.defaultBranch;
  form.values = initial(inputs.value);
  fieldErrors.value = {};
}
watch(() => `${props.repo.owner}/${props.repo.repo}/${wf.value.file}`, () => ((open.value = false), (started.value = ""), (error.value = ""), reset()), { immediate: true });
// An edited field's error is stale.
watch(
  () => JSON.stringify([form.ref, form.values]),
  () => {
    if (Object.keys(fieldErrors.value).length) (fieldErrors.value = {}), (error.value = "");
  },
);
const id = (n: string) => `wf-in-${n.replace(/[^A-Za-z0-9_-]/g, "_")}`;
async function run() {
  error.value = "";
  started.value = "";
  fieldErrors.value = problems(inputs.value, form.values);
  if (Object.keys(fieldErrors.value).length) return;
  busy.value = true;
  try {
    const ref = form.ref.trim();
    await done(
      api.POST("/repos/{owner}/{repo}/actions/workflows/{workflow}/dispatches", {
        params: { path: path.value },
        body: { ...(ref && ref !== props.defaultBranch ? { ref } : {}), ...(inputs.value.length ? { inputs: body(inputs.value, form.values) } : {}) },
      }),
    );
    open.value = false;
    started.value = `Started on ${ref || props.defaultBranch}. Its run appears below in a moment.`;
    emit("dispatched");
  } catch (e) {
    // The server names the input (inputs.<name>, or inputs) or the ref it refused.
    const errs = e instanceof ApiError ? (e.problem as { errors?: { field: string; message: string }[] } | undefined)?.errors : undefined;
    const by: Record<string, string> = {};
    for (const x of errs ?? []) {
      const name = x.field.startsWith("inputs.") ? x.field.slice(7) : x.field === "ref" ? "@ref" : "";
      if (name) by[name] = x.message;
    }
    fieldErrors.value = by;
    error.value = Object.keys(by).length ? "Check the fields marked above." : failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <section class="box wf" :aria-label="wf.name">
    <div class="box-header head">
      <div class="grow">
        <h3 class="hh">
          {{ wf.name }}{{ " " }}<span v-if="wf.state === 'disabled'" class="tag tag-outline muted">Disabled</span>
        </h3>
        <RouterLink :to="blobLink(repo, defaultBranch, wf.path)" class="small mono">{{ wf.path }}</RouterLink>
      </div>
      <template v-if="canWrite">
        <button type="button" class="btn btn-small" :disabled="busy" @click="toggle">
          <Icon :name="wf.state === 'active' ? 'stop' : 'play'" />{{ wf.state === "active" ? "Disable" : "Enable" }}
        </button>
        <button v-if="wf.dispatch && wf.state === 'active' && !wf.error" type="button" class="btn btn-small btn-primary" :aria-expanded="open" aria-controls="wf-run" @click="(open = !open), reset()">
          <Icon name="play" />Run workflow
        </button>
      </template>
    </div>
    <div class="pad stack-sm">
      <p v-if="wf.error" class="text-danger small" role="alert"><Icon name="alert" :size="12" /> It doesn't parse: {{ wf.error }}</p>
      <p v-if="wf.state === 'disabled'" class="small secondary">Disabled: nothing runs it, not pushes, schedules or Run workflow.</p>
      <div v-if="wf.schedules.length" class="small">
        <p class="label">Schedule</p>
        <ul class="sched">
          <li v-for="s in wf.schedules" :key="s.cron">
            <span :title="s.cron">{{ cronWords(s.cron) }}</span>{{ " " }}<span class="mono secondary">{{ s.cron }}</span
            ><template v-if="s.next_at && wf.state === 'active'"> · next <RelTime :at="s.next_at" /></template>
          </li>
        </ul>
      </div>
      <p v-if="!wf.dispatch && !wf.error" class="small secondary">It has no workflow_dispatch trigger, so it can't be run by hand.</p>
      <p v-else-if="wf.dispatch && !canWrite" class="small secondary">Someone who can write to Actions here can run it by hand.</p>
      <p v-if="started" class="small text-success" role="status"><Icon name="check" :size="12" /> {{ started }}</p>

      <form v-if="open" id="wf-run" class="run-form stack-sm" aria-label="Run workflow" novalidate @submit.prevent="run">
        <div class="field">
          <label for="wf-ref">Branch or tag</label>
          <input id="wf-ref" v-model="form.ref" class="input mono narrow-input" required autocomplete="off" spellcheck="false" :aria-invalid="!!fieldErrors['@ref']" />
          <p v-if="fieldErrors['@ref']" class="small text-danger ferr">{{ fieldErrors["@ref"] }}</p>
          <p v-else class="help small secondary">The workflow file is read from it.</p>
        </div>
        <div v-for="i in inputs" :key="i.name" class="field">
          <label v-if="i.type === 'boolean'" class="choice">
            <input :id="id(i.name)" v-model="form.values[i.name]" type="checkbox" /> <span class="mono">{{ i.name }}</span>
          </label>
          <template v-else>
            <label :for="id(i.name)"
              ><span class="mono">{{ i.name }}</span><span v-if="i.required" class="text-danger" aria-hidden="true"> *</span
              ><span v-if="i.required" class="sr-only"> (required)</span></label
            >
            <select v-if="i.type === 'choice'" :id="id(i.name)" v-model="form.values[i.name]" class="input narrow-input" :aria-invalid="!!fieldErrors[i.name]">
              <option v-if="!i.required" value="">(none)</option>
              <option v-for="o in i.options ?? []" :key="o" :value="o">{{ o }}</option>
            </select>
            <input
              v-else
              :id="id(i.name)"
              v-model="form.values[i.name]"
              :type="i.type === 'number' ? 'number' : 'text'"
              :step="i.type === 'number' ? 'any' : undefined"
              class="input narrow-input"
              :class="{ mono: i.type !== 'number' }"
              :placeholder="i.type === 'environment' ? 'an environment' : undefined"
              autocomplete="off"
              spellcheck="false"
              :aria-invalid="!!fieldErrors[i.name]"
            />
          </template>
          <p v-if="fieldErrors[i.name]" class="small text-danger ferr">{{ fieldErrors[i.name] }}</p>
          <p v-else-if="i.description" class="help small secondary">{{ i.description }}</p>
        </div>
        <div class="field-row">
          <button type="submit" class="btn btn-primary" :disabled="busy"><Icon name="play" />Run</button>
          <button type="button" class="btn" @click="open = false">Cancel</button>
        </div>
      </form>
      <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
    </div>
  </section>
</template>

<style scoped>
.head {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.hh {
  margin: 0;
  font-size: var(--font-size-base);
}

.grow {
  flex: 1;
  min-width: 0;
}

.pad {
  padding: var(--space-3) var(--space-4);
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.stack-sm p {
  margin: 0;
}

.pad:not(:has(> *)) {
  display: none;
}

.label {
  font-weight: var(--font-weight-semibold);
}

.sched {
  margin: var(--space-1) 0 0;
  padding-left: var(--space-4);
}

.run-form:not(:first-child) {
  padding-top: var(--space-3);
  border-top: var(--border-width) solid var(--color-border-subtle);
}

.ferr {
  margin: var(--space-1) 0 0;
}

.narrow-input {
  max-width: 360px;
}

.choice {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  font-weight: normal;
}
</style>
