<script setup lang="ts">
// Actions runners: those registered here, with their state, labels and
// class; a registration token to add more, shown once with the commands
// that use it; and removing one.
import { computed, reactive, ref } from "vue";
import type { RunnerToken } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { failure } from "@/lib/mutate";
import { usePaged } from "@/lib/paged";
import { registerCommands, type RunnerScope } from "@/lib/runnerScope";

const props = defineProps<{ scope: RunnerScope; scopeKey: string; noun: string }>();
const round = ref(0);
const runners = usePaged(() => `${props.scopeKey}#${round.value}`, (cursor) => props.scope.list(cursor));
const H = 3600;
const lifetimes = [
  { s: H, l: "1 hour" },
  { s: 24 * H, l: "1 day" },
  { s: 7 * 24 * H, l: "7 days" },
];
const form = reactive({ class: "standard" as "standard" | "agent", expires_in: H, open: false });
const fresh = ref<RunnerToken | null>(null);
const copied = ref("");
const busy = ref(false);
const error = ref("");
const commands = computed(() => (fresh.value ? registerCommands(location.origin, fresh.value.token) : []));
async function mint() {
  busy.value = true;
  error.value = "";
  try {
    fresh.value = await props.scope.token({ class: form.class, expires_in: form.expires_in });
    copied.value = "";
    form.open = false;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
async function copy(what: string, text: string) {
  await navigator.clipboard.writeText(text);
  copied.value = what;
}
const removing = ref<number | null>(null);
async function remove(id: number) {
  busy.value = true;
  error.value = "";
  try {
    await props.scope.remove(id);
    removing.value = null;
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const statusWords = { active: "Running a job", idle: "Idle", offline: "Offline" } as const;
const statusClass = { active: "text-success", idle: "text-success", offline: "muted" } as const;
const scopeWords = { repo: "this repository", org: "the organization", enterprise: "the enterprise" } as const;
</script>

<template>
  <section class="box" aria-labelledby="rn-h">
    <header class="box-header head">
      <h2 id="rn-h" class="h">Runners</h2>
      <button v-if="!form.open" type="button" class="btn btn-small btn-primary" @click="form.open = true">Add a runner</button>
    </header>
    <p class="intro small secondary">
      Machines that run this {{ noun }}'s Actions jobs: forgejo-runner or gitea-runner, registered with a token made here.
    </p>

    <form v-if="form.open" class="pad stack-sm note" aria-label="New registration token" @submit.prevent="mint">
      <div class="field">
        <span class="label">Class</span>
        <label class="choice">
          <input v-model="form.class" type="radio" name="rn-class" value="standard" />
          <span>Standard <span class="help small secondary">Runs people's workflows.</span></span>
        </label>
        <label class="choice">
          <input v-model="form.class" type="radio" name="rn-class" value="agent" />
          <span>Agent <span class="help small secondary">Runs only bots' and agents' work, and nothing else; standard runners never do.</span></span>
        </label>
      </div>
      <div class="field">
        <label for="rn-exp">Token valid for</label>
        <select id="rn-exp" v-model.number="form.expires_in" class="input narrow">
          <option v-for="x in lifetimes" :key="x.s" :value="x.s">{{ x.l }}</option>
        </select>
        <p class="help small secondary">Any number of runners may register with it until then.</p>
      </div>
      <div class="form-actions">
        <button type="submit" class="btn btn-primary" :disabled="busy">Create token</button>
        <button type="button" class="btn" @click="form.open = false">Cancel</button>
      </div>
    </form>

    <div v-if="fresh" class="pad stack-sm note fresh" role="status" aria-labelledby="rn-new-h">
      <h3 id="rn-new-h" class="h3">Register {{ fresh.class === "agent" ? "an agent" : "a standard" }} runner</h3>
      <p class="small">The token won't be shown again. It works until <RelTime :at="fresh.expires_at" />. On the runner's machine, run one of:</p>
      <div v-for="c in commands" :key="c.runner" class="cmd">
        <p class="small strong">{{ c.runner }}</p>
        <div class="field-row">
          <label :for="`rn-cmd-${c.runner}`" class="sr-only">{{ c.runner }} command</label>
          <input :id="`rn-cmd-${c.runner}`" :value="c.command" class="input mono grow" readonly @focus="($event.target as HTMLInputElement).select()" />
          <button type="button" class="btn" :aria-label="`Copy the ${c.runner} command`" @click="copy(c.runner, c.command)">
            <Icon name="copy" />{{ copied === c.runner ? "Copied" : "Copy" }}
          </button>
        </div>
      </div>
      <p><button type="button" class="btn btn-small" @click="fresh = null">Done</button></p>
    </div>
    <p v-if="error" class="text-danger pad err" role="alert">{{ error }}</p>

    <ErrorState v-if="runners.error" :error="runners.error" />
    <Loading v-else-if="runners.loading" />
    <p v-else-if="!runners.items.length" class="box-empty">No runners yet.</p>
    <ul v-else class="list">
      <li v-for="r in runners.items" :key="r.id" class="box-row row runner">
        <Icon name="cpu" :class="statusClass[r.status]" />
        <div class="grow">
          <p>
            <strong>{{ r.name }}</strong>
            {{ " " }}<span class="small" :class="statusClass[r.status]">{{ statusWords[r.status] }}</span>
            <span v-if="r.class === 'agent'" class="tag tag-outline">Agent</span>
            <span v-if="r.ephemeral" class="tag tag-outline" title="It takes one job, then goes">Ephemeral</span>
          </p>
          <p class="small secondary">
            <span v-if="r.labels.length" class="mono">{{ r.labels.join(", ") }}</span><span v-else>No labels</span>
            <template v-if="r.version"> · {{ r.version }}</template>
            · <template v-if="r.last_seen_at">seen <RelTime :at="r.last_seen_at" /></template><template v-else>never seen</template>
            <template v-if="r.scope !== scope.scope"> · from {{ scopeWords[r.scope] }}</template>
          </p>
        </div>
        <template v-if="r.scope === scope.scope">
          <button v-if="removing !== r.id" type="button" class="btn btn-small" :aria-label="`Remove ${r.name}`" @click="removing = r.id">Remove</button>
          <span v-else class="field-row">
            <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="remove(r.id)">Remove {{ r.name }}</button>
            <button type="button" class="btn btn-small" @click="removing = null">Cancel</button>
          </span>
        </template>
      </li>
    </ul>
    <LoadMore v-if="runners.next" :loading="runners.loadingMore" @more="runners.more" />
  </section>
</template>

<style scoped>
.head {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.h,
.h3 {
  margin: 0;
  font-size: var(--font-size-base);
}

.intro {
  margin: 0;
  padding: var(--space-3) var(--space-4);
  border-bottom: var(--border-width) solid var(--color-border-subtle);
}

.pad {
  padding: var(--space-4);
}

.err {
  margin: 0;
}

.note {
  border-bottom: var(--border-width) solid var(--color-border-subtle);
}

.fresh {
  background: var(--color-surface-inset);
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.stack-sm p,
.cmd p {
  margin: 0 0 var(--space-1);
}

.label {
  font-weight: var(--font-weight-semibold);
}

.choice {
  display: flex;
  align-items: baseline;
  gap: var(--space-2);
  font-weight: normal;
}

.narrow {
  max-width: 200px;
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
