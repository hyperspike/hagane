<script setup lang="ts">
// Settings › General › Custom properties: the enterprise's properties as
// this repo has them. Rulesets and policies select repos on them, so
// setting one is a policy change. A repo's admins set those defined as
// theirs to set; the rest only the enterprise's owners set.
import { computed, reactive, ref, watch } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { useRepo } from "@/lib/repo";
import { session } from "@/lib/session";

type Def = components["schemas"]["PropertyDefinition"];
type Value = string | boolean | string[];

const props = defineProps<{ canWrite: boolean }>();
const { ref: repoRef } = useRepo();
const enterprise = computed(() => session.user?.enterprise ?? "");
const defs = useLoad(enterprise, () =>
  enterprise.value ? call(api.GET("/enterprises/{enterprise}/properties", { params: { path: { enterprise: enterprise.value } } })) : Promise.resolve({ items: [] }),
);
const round = ref(0);
const values = useLoad(
  () => `${repoRef.value.owner}/${repoRef.value.repo}#${round.value}`,
  () => call(api.GET("/repos/{owner}/{repo}/properties", { params: { path: repoRef.value } })),
);

const editable = (d: Def) => props.canWrite && d.editable_by === "repo_admins";
const anyEditable = computed(() => (defs.data?.items ?? []).some(editable));

// The form: a string per string or select property ("" for none), a
// tri-state for true/false, and a list for multi-selects.
const form = reactive<Record<string, Value | "">>({});
watch(
  () => [defs.data, values.data] as const,
  ([d, v]) => {
    if (!d || !v) return;
    for (const def of d.items) {
      const cur = (v as Record<string, unknown>)[def.name];
      form[def.name] =
        def.type === "multi_select" ? (Array.isArray(cur) ? [...(cur as string[])] : []) : def.type === "true_false" ? (typeof cur === "boolean" ? String(cur) : "") : typeof cur === "string" ? cur : "";
    }
  },
  { immediate: true },
);

function shown(def: Def): string {
  const v = (values.data as Record<string, unknown> | undefined)?.[def.name];
  if (v === undefined || v === null || v === "" || (Array.isArray(v) && !v.length)) return "Not set";
  if (typeof v === "boolean") return v ? "True" : "False";
  return Array.isArray(v) ? v.join(", ") : String(v);
}
function toggle(name: string, opt: string, on: boolean) {
  const list = (form[name] as string[]) ?? [];
  form[name] = on ? [...list, opt] : list.filter((x) => x !== opt);
}

const busy = ref(false);
const status = ref("");
const error = ref("");
async function save() {
  busy.value = true;
  status.value = error.value = "";
  const body: Record<string, Value> = {};
  for (const d of defs.data?.items ?? []) {
    if (!editable(d)) continue;
    const v = form[d.name];
    if (d.type === "true_false") {
      if (v === "true" || v === "false") body[d.name] = v === "true";
    } else if (d.type === "multi_select") {
      if (Array.isArray(v) && v.length) body[d.name] = v;
    } else if (typeof v === "string" && v.trim()) body[d.name] = v.trim();
  }
  try {
    await call(api.PUT("/repos/{owner}/{repo}/properties", { params: { path: repoRef.value }, body }));
    round.value++;
    status.value = "Saved.";
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <section v-if="defs.error || values.error || !defs.data || defs.data.items.length" class="box" aria-labelledby="props-h">
    <header class="box-header"><h2 id="props-h" class="h-section">Custom properties</h2></header>
    <ErrorState v-if="defs.error || values.error" :error="(defs.error ?? values.error)!" />
    <Loading v-else-if="!defs.data || !values.data" />
    <form v-else class="form" @submit.prevent="save">
      <p class="help intro">Rulesets and policies apply to repositories by these, so changing one can change what applies here.</p>
      <div v-for="d in defs.data.items" :key="d.name" class="field">
        <template v-if="editable(d) && d.type === 'multi_select'">
          <fieldset class="field">
            <legend class="label mono">{{ d.name }}</legend>
            <label v-for="o in d.allowed_values" :key="o" class="choice">
              <input
                type="checkbox"
                :checked="(form[d.name] as string[]).includes(o)"
                @change="toggle(d.name, o, ($event.target as HTMLInputElement).checked)"
              />
              <span>{{ o }}</span>
            </label>
          </fieldset>
        </template>
        <template v-else>
          <label :for="`pp-${d.name}`" class="mono">{{ d.name }} <span v-if="d.required" class="muted small">(required)</span></label>
          <template v-if="editable(d)">
            <select v-if="d.type === 'single_select'" :id="`pp-${d.name}`" v-model="form[d.name]" class="input">
              <option value="">{{ d.required ? "The default" : "Not set" }}</option>
              <option v-for="o in d.allowed_values" :key="o" :value="o">{{ o }}</option>
            </select>
            <select v-else-if="d.type === 'true_false'" :id="`pp-${d.name}`" v-model="form[d.name]" class="input">
              <option value="">{{ d.required ? "The default" : "Not set" }}</option>
              <option value="true">True</option>
              <option value="false">False</option>
            </select>
            <input v-else :id="`pp-${d.name}`" v-model="form[d.name]" class="input" autocomplete="off" spellcheck="false" />
          </template>
          <p v-else :id="`pp-${d.name}`" class="value">
            {{ shown(d) }} <span class="muted small">· {{ d.editable_by === "enterprise" ? "set by the enterprise's owners" : "set by the repository's admins" }}</span>
          </p>
        </template>
        <span v-if="d.description" class="help">{{ d.description }}</span>
      </div>
      <div v-if="anyEditable" class="form-actions">
        <button type="submit" class="btn btn-primary" :disabled="busy">{{ busy ? "Saving…" : "Save properties" }}</button>
        <span v-if="status" class="text-success" role="status">{{ status }}</span>
        <span v-if="error" class="text-danger" role="alert">{{ error }}</span>
      </div>
    </form>
  </section>
</template>

<style scoped>
.intro,
.value {
  margin: 0;
}

fieldset.field {
  border: 0;
  padding: 0;
  margin: 0;
}
</style>
