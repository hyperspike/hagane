<script setup lang="ts">
// An issue's type and field values in its sidebar. Those who triage change
// them: the type from the owner's types, a value by its field's kind. A
// field for other types shows only while it still holds a value.
import { computed, reactive, ref } from "vue";
import { api } from "@/api/client";
import type { IssueField, IssueType } from "@/api/types";
import Icon from "@/components/Icon.vue";
import LabelChip from "@/components/LabelChip.vue";
import { issuesLink, type RepoRef } from "@/lib/links";
import { call } from "@/lib/load";
import { COLORS, fieldsFor, parsed, shown } from "@/lib/planning";
import type { Thread } from "@/lib/thread";

const props = defineProps<{ t: Thread; repo: RepoRef }>();
const i = computed(() => props.t.issue.data!);
const can = computed(() => i.value.viewer_can.triage);

const types = ref<IssueType[]>([]);
const fields = ref<IssueField[]>([]);
const loaded = ref(false);
async function load() {
  if (loaded.value) return;
  const [ts, fs] = await Promise.all([
    call(api.GET("/repos/{owner}/{repo}/issue-types", { params: { path: props.repo } })),
    call(api.GET("/repos/{owner}/{repo}/issue-fields", { params: { path: props.repo } })),
  ]);
  types.value = ts.items;
  fields.value = fs.items;
  loaded.value = true;
}
// Those who triage see every field they may set, so load them at once.
if (can.value) void load().catch(() => {});

const open = reactive({ type: false, field: "" });
async function openTypes() {
  open.type = !open.type;
  if (open.type) await load();
}
const valueOf = (f: { id: string }) => i.value.issue_field_values.find((v) => v.issue_field_id === f.id);
const shownFields = computed(() => {
  const mine = new Set(fieldsFor(fields.value, i.value.type).map((f) => f.id));
  const set = i.value.issue_field_values.map((v) => v.issue_field_id);
  return fields.value.filter((f) => mine.has(f.id) || set.includes(f.id));
});
const draft = ref("");
function edit(f: IssueField) {
  open.field = open.field === f.id ? "" : f.id;
  const v = valueOf(f);
  draft.value = f.data_type === "single_select" ? (v?.single_select_option?.id ?? "") : shown(v);
}
async function setValue(f: IssueField, raw: string) {
  const value = f.data_type === "single_select" ? raw || null : parsed(f, raw);
  await props.t.update({ issue_field_values: [{ field: f.id, value }] });
  if (!props.t.error) open.field = "";
}
</script>

<template>
  <section v-if="i.type || can" class="side-section" aria-labelledby="s-type">
    <div class="side-head">
      <h2 id="s-type" class="h2">Type</h2>
      <button v-if="can" type="button" class="btn btn-small icon-btn" aria-label="Edit type" :aria-expanded="open.type" @click="openTypes">
        <Icon name="gear" />
      </button>
    </div>
    <ul v-if="open.type" class="picker" aria-label="Choose a type">
      <li v-for="ty in types.filter((x) => x.is_enabled)" :key="ty.id">
        <button type="button" class="link-button" :aria-pressed="i.type?.id === ty.id" :disabled="t.busy" @click="(t.update({ type: ty.name }), (open.type = false))">
          <LabelChip :name="ty.name" :color="COLORS[ty.color]" :description="ty.description" />
        </button>
      </li>
      <li v-if="i.type"><button type="button" class="link-button" :disabled="t.busy" @click="(t.update({ clear_type: true }), (open.type = false))">Clear the type</button></li>
      <li v-if="loaded && !types.length" class="small muted">This owner has no issue types.</li>
    </ul>
    <p v-if="!i.type" class="small muted">None</p>
    <LabelChip v-else :name="i.type.name" :color="COLORS[i.type.color]" :description="i.type.description" :to="issuesLink(repo, { type: i.type.name })" />
  </section>
  <section v-for="f in shownFields" :key="f.id" class="side-section" :aria-labelledby="`s-field-${f.id}`">
    <div class="side-head">
      <h2 :id="`s-field-${f.id}`" class="h2">{{ f.name }}</h2>
      <button v-if="can" type="button" class="btn btn-small icon-btn" :aria-label="`Edit ${f.name}`" :aria-expanded="open.field === f.id" @click="edit(f)">
        <Icon name="gear" />
      </button>
    </div>
    <form v-if="open.field === f.id" class="field-row" @submit.prevent="setValue(f, draft)">
      <label :for="`if-${f.id}`" class="sr-only">{{ f.name }}</label>
      <select v-if="f.data_type === 'single_select'" :id="`if-${f.id}`" v-model="draft" class="input input-small grow">
        <option value="">None</option>
        <option v-for="o in f.options" :key="o.id" :value="o.id">{{ o.name }}</option>
      </select>
      <input
        v-else
        :id="`if-${f.id}`"
        v-model="draft"
        class="input input-small grow"
        :type="f.data_type === 'number' ? 'number' : f.data_type === 'date' ? 'date' : 'text'"
        :step="f.data_type === 'number' ? 'any' : undefined"
        maxlength="1024"
        autocomplete="off"
      />
      <button type="submit" class="btn btn-small" :disabled="t.busy">Set</button>
    </form>
    <p v-if="!valueOf(f)" class="small muted">None</p>
    <RouterLink v-else :to="issuesLink(repo, { field: `${f.name}:${shown(valueOf(f))}` })" class="small">{{ shown(valueOf(f)) }}</RouterLink>
  </section>
</template>
