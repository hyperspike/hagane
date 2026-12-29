<script setup lang="ts">
// Detection rules (security-signals.md §4.3, §4.4): the built-ins, the
// enterprise's own and its orgs'. Each can be tried on the last week of
// signals, which raises nothing; tuned (mode, thresholds, who it never
// fires for); and written out as Sigma. Custom rules come in as Sigma and
// can be deleted. An org's page sees the enterprise's rules but changes
// only its own.
import { computed, reactive, ref } from "vue";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { plural } from "@/lib/format";
import { useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { deleteRule, exportSigma, importSigma, listRules, scopeKey, testRule, updateRule, type SecurityScope } from "@/lib/securityCalls";

type Rule = components["schemas"]["SecurityRule"];
type Mode = components["schemas"]["SecurityRuleMode"];
type TestResult = components["schemas"]["SecurityRuleTestResult"];

const props = defineProps<{ scope: SecurityScope; canWrite: boolean }>();
const round = ref(0);
const rules = useLoad(
  () => `${scopeKey(props.scope)}#rules#${round.value}`,
  () => listRules(props.scope),
);
const orgLogin = computed(() => (props.scope.kind === "org" ? props.scope.login : ""));
/** Whether this page changes r: built-ins and the enterprise's own on the enterprise's page, an org's own on its. */
const mine = (r: Rule) => (r.custom ? r.org === orgLogin.value : props.scope.kind === "enterprise");

const error = ref("");
const note = ref("");
const busy = ref(false);
async function run(f: () => Promise<unknown>) {
  busy.value = true;
  error.value = "";
  note.value = "";
  try {
    await f();
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}

interface Draft {
  mode: Mode;
  thresholds: number[];
  exclusions: string;
}
const editing = ref("");
const draft = reactive<Draft>({ mode: "notify", thresholds: [], exclusions: "" });
function edit(r: Rule) {
  editing.value = r.id;
  draft.mode = r.mode;
  draft.thresholds = r.limits.map((l) => l.threshold);
  draft.exclusions = r.exclusions.join(", ");
  tried.delete(r.id);
}
const thresholdsOf = (r: Rule) => draft.thresholds.map((t, i) => (!r.custom && t === r.limits[i]?.default_threshold ? 0 : t));
const save = (r: Rule) =>
  run(async () => {
    const got = await updateRule(props.scope, r.id, { mode: draft.mode, thresholds: thresholdsOf(r), exclusions: draft.exclusions.split(/[\s,]+/).filter(Boolean) });
    if (!got) note.value = "Sent to your person for approval.";
    editing.value = "";
    round.value++;
  });

const tried = reactive(new Map<string, TestResult>());
const trying = ref("");
const tryIt = (r: Rule) =>
  run(async () => {
    trying.value = r.id;
    try {
      tried.set(r.id, await testRule(props.scope, { rule_id: r.id, ...(editing.value === r.id ? { thresholds: thresholdsOf(r) } : {}) }));
    } finally {
      trying.value = "";
    }
  });

const sigma = reactive(new Map<string, string>());
const showSigma = (r: Rule) =>
  run(async () => {
    if (sigma.has(r.id)) sigma.delete(r.id);
    else sigma.set(r.id, (await exportSigma(props.scope, r.id)).sigma);
  });

const deleting = ref("");
const remove = (r: Rule) =>
  run(async () => {
    await deleteRule(props.scope, r.id);
    deleting.value = "";
    round.value++;
  });

const importing = ref(false);
const sigmaText = ref("");
const doImport = () =>
  run(async () => {
    const got = await importSigma(props.scope, sigmaText.value);
    note.value = got ? `Imported ${got.name}, in notify.` : "Sent to your person for approval.";
    sigmaText.value = "";
    importing.value = false;
    round.value++;
  });

const window = (s: number) => (s % 86400 === 0 ? `${s / 86400} d` : s % 3600 === 0 ? `${s / 3600} h` : s % 60 === 0 ? `${s / 60} min` : `${s} s`);
const per: Record<string, string> = { principal: "per person", credential: "per credential", address: "per address", repo: "per repository", issuer: "per issuer" };
/** What a limit also counts by (SecurityRuleLimit.by), as words. */
const by: Record<string, string> = { blob: "and workflow file", leaked_credential_id: "and token" };
const perOf = (l: Rule["limits"][number]) => (per[l.group] ?? l.group) + (l.by ? ` ${by[l.by] ?? `and ${l.by.replaceAll("_", " ")}`}` : "");
const modes: Mode[] = ["off", "notify", "enforce"];
const noSigma = (r: Rule) => r.kind === "first_seen" || r.kind === "travel" || r.kind === "boundary" || (r.kind === "sequence" && !r.match.classes.length);
</script>

<template>
  <section class="box" aria-labelledby="sr-h">
    <header class="box-header head">
      <h3 id="sr-h" class="h">Rules</h3>
      <button v-if="canWrite" type="button" class="btn btn-small" :aria-expanded="importing" @click="importing = !importing">
        <Icon name="download" />Import Sigma
      </button>
    </header>
    <form v-if="importing" class="box-row stack-tight" @submit.prevent="doImport">
      <label for="sr-sigma" class="small secondary">
        A Sigma correlation (event_count, value_count or temporal_ordered) over base rules of product hagane, category signals: what a rule's Sigma
        here looks like. It comes in as notify.
      </label>
      <textarea id="sr-sigma" v-model="sigmaText" class="input mono sigma-in" rows="10" spellcheck="false" maxlength="65536" />
      <div class="field-row">
        <button type="submit" class="btn btn-small btn-primary" :disabled="busy || !sigmaText.trim()">Import</button>
        <button type="button" class="btn btn-small" @click="importing = false">Cancel</button>
      </div>
    </form>
    <p v-if="error || note" :class="error ? 'text-danger' : 'secondary'" class="pad" role="status">{{ error || note }}</p>
    <ErrorState v-if="rules.error" :error="rules.error" />
    <Loading v-else-if="!rules.data" />
    <ul v-else class="list">
      <li v-for="r in rules.data.items" :key="r.id" class="box-row rule">
        <div class="grow stack-tight">
          <p>
            <strong>{{ r.name }}</strong>
            <span class="tag tag-outline small here">{{ r.mode }}</span>
            <span v-if="r.custom" class="tag small here">{{ r.org ? `${r.org}'s` : "custom" }}</span>
            <span v-if="!r.custom && r.mode !== r.recommended_mode" class="small secondary here">recommended: {{ r.recommended_mode }}</span>
          </p>
          <p class="small secondary">{{ r.description }}</p>
          <p class="small secondary">
            <template v-for="(l, i) in r.limits" :key="i">
              <template v-if="i"> · </template>{{ l.threshold }}<template v-if="r.kind === 'travel'"> km/h</template> in {{ window(l.window_seconds) }} {{ perOf(l) }}<template v-if="l.anonymous"> (anonymous)</template><template v-if="!r.custom && l.threshold !== l.default_threshold"> (default {{ l.default_threshold }})</template>
            </template>
            <template v-if="r.exclusions.length"> · never for {{ r.exclusions.join(", ") }}</template>
            <template v-if="r.updated_at"> · changed <RelTime :at="r.updated_at" /></template>
          </p>
          <form v-if="editing === r.id" class="stack-tight edit" @submit.prevent="save(r)">
            <div class="field-row">
              <label v-for="m in modes" :key="m" class="choice small"><input v-model="draft.mode" type="radio" :value="m" /> {{ m }}</label>
            </div>
            <div v-for="(l, i) in r.limits" :key="i" class="field-row small">
              <label :for="`th-${r.id}-${i}`">Threshold {{ perOf(l) }}, {{ window(l.window_seconds) }}</label>
              <input :id="`th-${r.id}-${i}`" v-model.number="draft.thresholds[i]" class="input num" type="number" min="1" max="1000000" />
            </div>
            <input v-model="draft.exclusions" class="input" placeholder="Never for: logins, comma-separated" aria-label="Exclusions" />
            <div class="field-row">
              <button type="submit" class="btn btn-small btn-primary" :disabled="busy">Save</button>
              <button v-if="r.kind !== 'boundary'" type="button" class="btn btn-small" :disabled="busy" @click="tryIt(r)">Try these thresholds</button>
              <button type="button" class="btn btn-small" @click="editing = ''">Cancel</button>
            </div>
          </form>
          <div v-if="trying === r.id" class="small secondary"><Loading /></div>
          <div v-else-if="tried.has(r.id)" class="trial small" role="status">
            <p>
              Over {{ plural(tried.get(r.id)!.signals_read, "signal") }} from <RelTime :at="tried.get(r.id)!.from" />:
              <strong>{{ tried.get(r.id)!.findings.length ? plural(tried.get(r.id)!.findings.length, "finding") : "nothing" }}</strong> would have been raised.
              <template v-if="tried.get(r.id)!.truncated"> Only the oldest 200,000 signals were read.</template>
            </p>
            <ul v-if="tried.get(r.id)!.findings.length" class="list">
              <li v-for="f in tried.get(r.id)!.findings.slice(0, 10)" :key="f.group + f.first_at">
                {{ f.actor || f.group }}: {{ f.count }} (threshold {{ f.threshold }}), <RelTime :at="f.first_at" />
              </li>
            </ul>
          </div>
          <pre v-if="sigma.has(r.id)" class="mono sigma small">{{ sigma.get(r.id) }}</pre>
          <div v-if="deleting === r.id" class="field-row">
            <span class="small">Delete {{ r.name }}? Its findings stay.</span>
            <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="remove(r)">Delete it</button>
            <button type="button" class="btn btn-small" @click="deleting = ''">Cancel</button>
          </div>
        </div>
        <div class="field-row actions">
          <button v-if="editing !== r.id && r.kind !== 'boundary'" type="button" class="btn btn-small" :disabled="busy" @click="tryIt(r)">Try it</button>
          <button v-if="!noSigma(r)" type="button" class="btn btn-small" :aria-expanded="sigma.has(r.id)" @click="showSigma(r)">Sigma</button>
          <template v-if="canWrite && mine(r)">
            <button v-if="editing !== r.id" type="button" class="btn btn-small" @click="edit(r)">Tune</button>
            <button v-if="r.custom && deleting !== r.id" type="button" class="btn btn-small btn-danger" @click="deleting = r.id">Delete</button>
          </template>
        </div>
      </li>
    </ul>
  </section>
</template>

<style scoped>
.head {
  justify-content: space-between;
}

.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.pad {
  margin: 0;
  padding: var(--space-3) var(--space-4) 0;
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.rule {
  align-items: flex-start;
}

.rule p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}

.here {
  margin-left: var(--space-2);
}

.stack-tight {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.edit {
  margin-top: var(--space-1);
}

.num {
  width: 8em;
}

.actions {
  flex-wrap: wrap;
  justify-content: flex-end;
}

.trial {
  padding: var(--space-2) var(--space-3);
  border-left: 2px solid var(--color-border-default);
}

.sigma {
  margin: 0;
  padding: var(--space-2) var(--space-3);
  max-height: 24em;
  overflow: auto;
  background: var(--color-surface-inset);
  border-radius: 4px;
  white-space: pre;
}

.sigma-in {
  width: 100%;
  font-size: var(--font-size-small);
}
</style>
