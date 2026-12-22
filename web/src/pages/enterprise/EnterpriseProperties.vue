<script setup lang="ts">
// Enterprise settings › Custom properties: what every repository can be
// labelled with (a team, a tier, compliance), who may set it, and setting
// values on repositories. Rulesets choose repositories by them.
import { computed, reactive, ref } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { useEnterprise } from "@/lib/enterprise";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";

type Def = components["schemas"]["PropertyDefinition"];
type Type = Def["type"];
const { slug, can } = useEnterprise();
const write = computed(() => can("enterprise.properties.write"));
const round = ref(0);
const defs = useLoad(
  () => `${slug.value}#${round.value}`,
  () => call(api.GET("/enterprises/{enterprise}/properties", { params: { path: { enterprise: slug.value } } })),
);
const TYPES: Record<Type, string> = { string: "Text", single_select: "One of a list", multi_select: "Any of a list", true_false: "Yes or no" };
const selects = (t: Type) => t === "single_select" || t === "multi_select";
const shown = (d: Def) => {
  const v = d.default_value;
  if (v === undefined || v === null) return "";
  if (Array.isArray(v)) return v.join(", ");
  if (typeof v === "boolean") return v ? "yes" : "no";
  return String(v);
};

// One form for new and edit.
const blank = () => ({ name: "", type: "string" as Type, description: "", allowed: "", required: false, def: "", defMulti: [] as string[], editable_by: "enterprise" as Def["editable_by"] });
const form = reactive(blank());
const editing = ref<string | null>(null); // "" for new
const error = ref("");
const busy = ref(false);
const allowed = computed(() => form.allowed.split("\n").map((s) => s.trim()).filter(Boolean));
function open(d?: Def) {
  error.value = "";
  if (!d) return Object.assign(form, blank()), (editing.value = "");
  const v = d.default_value;
  Object.assign(form, {
    name: d.name,
    type: d.type,
    description: d.description,
    allowed: d.allowed_values.join("\n"),
    required: d.required,
    def: typeof v === "boolean" ? String(v) : typeof v === "string" ? v : "",
    defMulti: Array.isArray(v) ? [...(v as string[])] : [],
    editable_by: d.editable_by,
  });
  editing.value = d.name;
}
function defaultValue(): unknown {
  if (form.type === "multi_select") return form.defMulti.length ? form.defMulti : undefined;
  if (form.type === "true_false") return form.def === "" ? undefined : form.def === "true";
  return form.def.trim() || undefined;
}
async function save() {
  busy.value = true;
  error.value = "";
  try {
    const dv = defaultValue();
    if (editing.value === "") {
      await call(
        api.POST("/enterprises/{enterprise}/properties", {
          params: { path: { enterprise: slug.value } },
          body: {
            name: form.name.trim(),
            type: form.type,
            required: form.required,
            editable_by: form.editable_by,
            ...(form.description.trim() ? { description: form.description.trim() } : {}),
            ...(selects(form.type) ? { allowed_values: allowed.value } : {}),
            ...(dv !== undefined ? { default_value: dv } : {}),
          },
        }),
      );
    } else {
      await call(
        api.PATCH("/enterprises/{enterprise}/properties/{property}", {
          params: { path: { enterprise: slug.value, property: editing.value! } },
          body: {
            description: form.description.trim(),
            required: form.required,
            editable_by: form.editable_by,
            ...(selects(form.type) ? { allowed_values: allowed.value } : {}),
            ...(dv !== undefined ? { default_value: dv } : form.required ? {} : { clear_default: true }),
          },
        }),
      );
    }
    editing.value = null;
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const listError = ref("");
async function remove(d: Def) {
  if (!confirm(`Delete the property ${d.name}? Every repository's value goes with it, and rulesets that choose by it match nothing.`)) return;
  listError.value = "";
  try {
    await done(api.DELETE("/enterprises/{enterprise}/properties/{property}", { params: { path: { enterprise: slug.value, property: d.name } } }));
    round.value++;
  } catch (e) {
    listError.value = failure(e);
  }
}

// Set values on repositories.
const setter = reactive({ repos: "", prop: "", value: "", multi: [] as string[], unset: false, busy: false, error: "", done: "" });
const setDef = computed(() => defs.data?.items.find((d) => d.name === setter.prop));
async function apply() {
  const d = setDef.value;
  if (!d) return;
  setter.busy = true;
  setter.error = "";
  setter.done = "";
  try {
    const repositories = setter.repos.split(/[\s,]+/).filter(Boolean);
    const value = setter.unset ? null : d.type === "multi_select" ? setter.multi : d.type === "true_false" ? setter.value === "true" : setter.value;
    await done(api.PATCH("/enterprises/{enterprise}/repo-properties", { params: { path: { enterprise: slug.value } }, body: { repositories, properties: { [d.name]: value } } }));
    setter.done = `Set on ${repositories.length} ${repositories.length === 1 ? "repository" : "repositories"}.`;
  } catch (e) {
    setter.error = failure(e);
  } finally {
    setter.busy = false;
  }
}
</script>

<template>
  <div class="stack">
    <div class="head">
      <div>
        <h2 class="h">Custom properties</h2>
        <p class="secondary small intro">Labels every repository can carry, such as its team or tier. Rulesets can choose repositories by them.</p>
      </div>
      <button v-if="write && editing === null" type="button" class="btn btn-primary" @click="open()"><Icon name="plus" />New property</button>
    </div>
    <p v-if="listError" class="text-danger" role="alert">{{ listError }}</p>

    <form v-if="editing !== null" class="box" :aria-label="editing ? `Edit ${editing}` : 'New property'" @submit.prevent="save">
      <h3 class="box-header hh">{{ editing ? `Edit ${editing}` : "New property" }}</h3>
      <fieldset class="pad stack-sm plain" :disabled="busy">
        <div class="two">
          <div class="field">
            <label for="ep-name">Name</label>
            <input id="ep-name" v-model="form.name" class="input mono" required maxlength="63" pattern="[a-z][a-z0-9_\-]*" :disabled="!!editing" autocomplete="off" spellcheck="false" placeholder="team" />
          </div>
          <div class="field">
            <label for="ep-type">Type</label>
            <select id="ep-type" v-model="form.type" class="input" :disabled="!!editing" @change="(form.def = ''), (form.defMulti = [])">
              <option v-for="(l, t) in TYPES" :key="t" :value="t">{{ l }}</option>
            </select>
          </div>
        </div>
        <div class="field">
          <label for="ep-desc">Description <span class="muted">(optional)</span></label>
          <input id="ep-desc" v-model="form.description" class="input" maxlength="500" />
        </div>
        <div v-if="selects(form.type)" class="field">
          <label for="ep-allowed">Choices</label>
          <textarea id="ep-allowed" v-model="form.allowed" class="input" rows="4" required />
          <p class="help small secondary">One a line.</p>
        </div>
        <div class="field">
          <label for="ep-def">Default <span class="muted">{{ form.required ? "(needed when required)" : "(optional)" }}</span></label>
          <input v-if="form.type === 'string'" id="ep-def" v-model="form.def" class="input" maxlength="75" />
          <select v-else-if="form.type === 'single_select'" id="ep-def" v-model="form.def" class="input narrow-input">
            <option value="">None</option>
            <option v-for="a in allowed" :key="a" :value="a">{{ a }}</option>
          </select>
          <select v-else-if="form.type === 'true_false'" id="ep-def" v-model="form.def" class="input narrow-input">
            <option value="">None</option>
            <option value="true">Yes</option>
            <option value="false">No</option>
          </select>
          <div v-else id="ep-def" class="checks">
            <label v-for="a in allowed" :key="a" class="choice"><input v-model="form.defMulti" type="checkbox" :value="a" /> {{ a }}</label>
            <span v-if="!allowed.length" class="small secondary">Add choices first.</span>
          </div>
        </div>
        <label class="choice"><input v-model="form.required" type="checkbox" /> Required: every repository has a value (the default until one is set)</label>
        <div class="field">
          <span class="label">Who sets a repository's value</span>
          <label class="choice"><input v-model="form.editable_by" type="radio" value="enterprise" /> Only enterprise owners</label>
          <label class="choice"><input v-model="form.editable_by" type="radio" value="repo_admins" /> Repository admins too (they could move their repository in or out of a ruleset)</label>
        </div>
        <div class="field-row">
          <button type="submit" class="btn btn-primary">{{ editing ? "Save" : "Create property" }}</button>
          <button type="button" class="btn" @click="editing = null">Cancel</button>
        </div>
        <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
      </fieldset>
    </form>

    <section class="box" aria-labelledby="ep-list-h">
      <h3 id="ep-list-h" class="box-header hh">Properties</h3>
      <ErrorState v-if="defs.error" :error="defs.error" />
      <Loading v-else-if="!defs.data" />
      <p v-else-if="!defs.data.items.length" class="box-empty">No properties yet.</p>
      <ul v-else class="list">
        <li v-for="d in defs.data.items" :key="d.name" class="row">
          <div class="grow">
            <p>
              <span class="mono strong">{{ d.name }}</span>{{ " " }}<span class="tag tag-outline">{{ TYPES[d.type] }}</span
              >{{ " " }}<span v-if="d.required" class="tag tag-outline">Required</span>
            </p>
            <p v-if="d.description" class="small secondary">{{ d.description }}</p>
            <p class="small secondary">
              <template v-if="d.allowed_values.length">{{ d.allowed_values.join(", ") }}. </template>
              <template v-if="shown(d)">Default {{ shown(d) }}. </template>
              {{ d.editable_by === "repo_admins" ? "Repository admins can set it." : "Only enterprise owners set it." }}
            </p>
          </div>
          <template v-if="write">
            <button type="button" class="btn btn-small" :aria-label="`Edit ${d.name}`" @click="open(d)"><Icon name="pencil" />Edit</button>
            <button type="button" class="btn btn-small btn-danger" :aria-label="`Delete ${d.name}`" @click="remove(d)"><Icon name="trash" /></button>
          </template>
        </li>
      </ul>
    </section>

    <form v-if="write && defs.data?.items.length" class="box" aria-labelledby="ep-set-h" @submit.prevent="apply">
      <h3 id="ep-set-h" class="box-header hh">Set on repositories</h3>
      <fieldset class="pad stack-sm plain" :disabled="setter.busy">
        <div class="field">
          <label for="ep-repos">Repositories</label>
          <input id="ep-repos" v-model="setter.repos" class="input mono" required placeholder="acme/widgets, acme/site" autocomplete="off" spellcheck="false" />
          <p class="help small secondary">org/name, separated by commas or spaces; up to 30.</p>
        </div>
        <div class="two">
          <div class="field">
            <label for="ep-prop">Property</label>
            <select id="ep-prop" v-model="setter.prop" class="input" required @change="(setter.value = ''), (setter.multi = [])">
              <option value="" disabled>Choose…</option>
              <option v-for="d in defs.data.items" :key="d.name" :value="d.name">{{ d.name }}</option>
            </select>
          </div>
          <div v-if="setDef" class="field">
            <label for="ep-val">Value</label>
            <input v-if="setDef.type === 'string'" id="ep-val" v-model="setter.value" class="input" :disabled="setter.unset" maxlength="75" />
            <select v-else-if="setDef.type === 'single_select'" id="ep-val" v-model="setter.value" class="input" :disabled="setter.unset">
              <option v-for="a in setDef.allowed_values" :key="a" :value="a">{{ a }}</option>
            </select>
            <select v-else-if="setDef.type === 'true_false'" id="ep-val" v-model="setter.value" class="input" :disabled="setter.unset">
              <option value="true">Yes</option>
              <option value="false">No</option>
            </select>
            <div v-else id="ep-val" class="checks">
              <label v-for="a in setDef.allowed_values" :key="a" class="choice"><input v-model="setter.multi" type="checkbox" :value="a" :disabled="setter.unset" /> {{ a }}</label>
            </div>
          </div>
        </div>
        <label class="choice"><input v-model="setter.unset" type="checkbox" /> Unset it instead (the default applies)</label>
        <div class="field-row">
          <button type="submit" class="btn btn-primary" :disabled="!setDef">Set</button>
          <span v-if="setter.done" class="small text-success" role="status">{{ setter.done }}</span>
        </div>
        <p v-if="setter.error" class="text-danger" role="alert">{{ setter.error }}</p>
      </fieldset>
    </form>
  </div>
</template>

<style scoped>
.head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: var(--space-3);
}

.h {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro {
  margin: var(--space-1) 0 0;
}

.hh {
  margin: 0;
  font-size: var(--font-size-base);
}

.pad {
  padding: var(--space-4);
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

.two {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: var(--space-3);
}

.narrow-input {
  max-width: 240px;
}

.label {
  font-weight: var(--font-weight-semibold);
}

.choice {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  font-weight: normal;
}

.checks {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-1) var(--space-3);
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.row {
  display: flex;
  align-items: center;
  gap: var(--space-3);
  padding: var(--space-3) var(--space-4);
}

.row + .row {
  border-top: var(--border-width) solid var(--color-border-subtle);
}

.row p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}
</style>
