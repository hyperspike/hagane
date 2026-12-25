<script setup lang="ts">
// An enterprise's detection rules: each one's mode (off, notify or
// enforce), its thresholds and who it never fires for. Built-ins start in
// notify; the recommended mode is where each goes once it's tuned.
import { reactive, ref } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";

type Rule = components["schemas"]["SecurityRule"];
type Mode = components["schemas"]["SecurityRuleMode"];

const props = defineProps<{ slug: string; canWrite: boolean }>();
const round = ref(0);
const rules = useLoad(
  () => `${props.slug}#${round.value}`,
  () => call(api.GET("/enterprises/{enterprise}/security/rules", { params: { path: { enterprise: props.slug } } })),
);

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
  error.value = "";
}
const busy = ref(false);
const error = ref("");
const note = ref("");
async function save(r: Rule) {
  busy.value = true;
  error.value = "";
  note.value = "";
  try {
    const res = await api.PATCH("/enterprises/{enterprise}/security/rules/{rule_id}", {
      params: { path: { enterprise: props.slug, rule_id: r.id } },
      body: {
        mode: draft.mode,
        thresholds: draft.thresholds.map((t, i) => (t === r.limits[i]?.default_threshold ? 0 : t)),
        exclusions: draft.exclusions.split(/[\s,]+/).filter(Boolean),
      },
    });
    if (res.response.status === 202) note.value = "Sent to your person for approval.";
    else await call(Promise.resolve(res));
    editing.value = "";
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}

const window = (s: number) => (s % 86400 === 0 ? `${s / 86400} d` : s % 3600 === 0 ? `${s / 3600} h` : s % 60 === 0 ? `${s / 60} min` : `${s} s`);
const per: Record<string, string> = { principal: "per person", credential: "per credential", address: "per address", repo: "per repository" };
const modes: Mode[] = ["off", "notify", "enforce"];
</script>

<template>
  <section class="box" aria-labelledby="sr-h">
    <header class="box-header"><h3 id="sr-h" class="h">Rules</h3></header>
    <p v-if="error || note" :class="error ? 'text-danger' : 'secondary'" class="pad" role="status">{{ error || note }}</p>
    <ErrorState v-if="rules.error" :error="rules.error" />
    <Loading v-else-if="!rules.data" />
    <ul v-else class="list">
      <li v-for="r in rules.data.items" :key="r.id" class="box-row rule">
        <div class="grow">
          <p>
            <strong>{{ r.name }}</strong>
            <span class="tag tag-outline small here">{{ r.mode }}</span>
            <span v-if="r.mode !== r.recommended_mode" class="small secondary here">recommended: {{ r.recommended_mode }}</span>
          </p>
          <p class="small secondary">{{ r.description }}</p>
          <p class="small secondary">
            <template v-for="(l, i) in r.limits" :key="i">
              <template v-if="i"> · </template>{{ l.threshold }} in {{ window(l.window_seconds) }} {{ per[l.group] ?? l.group }}<template v-if="l.anonymous"> (anonymous)</template><template v-if="l.threshold !== l.default_threshold"> (default {{ l.default_threshold }})</template>
            </template>
            <template v-if="r.exclusions.length"> · never for {{ r.exclusions.join(", ") }}</template>
          </p>
          <form v-if="editing === r.id" class="stack-tight edit" @submit.prevent="save(r)">
            <div class="field-row">
              <label v-for="m in modes" :key="m" class="choice small"><input v-model="draft.mode" type="radio" :value="m" /> {{ m }}</label>
            </div>
            <div v-for="(l, i) in r.limits" :key="i" class="field-row small">
              <label :for="`th-${r.id}-${i}`">Threshold {{ per[l.group] ?? l.group }}, {{ window(l.window_seconds) }}</label>
              <input :id="`th-${r.id}-${i}`" v-model.number="draft.thresholds[i]" class="input num" type="number" min="1" max="1000000" />
            </div>
            <input v-model="draft.exclusions" class="input" placeholder="Never for: logins, comma-separated" aria-label="Exclusions" />
            <div class="field-row">
              <button type="submit" class="btn btn-small btn-primary" :disabled="busy">Save</button>
              <button type="button" class="btn btn-small" @click="editing = ''">Cancel</button>
            </div>
          </form>
        </div>
        <button v-if="canWrite && editing !== r.id" type="button" class="btn btn-small" @click="edit(r)">Tune</button>
      </li>
    </ul>
  </section>
</template>

<style scoped>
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
  margin-top: var(--space-2);
}

.num {
  width: 8em;
}
</style>
