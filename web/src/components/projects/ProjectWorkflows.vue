<script setup lang="ts">
// A project's workflows, GitHub's six and Hagane's Status sets closed:
// each switched on or off, and what it sets or matches. Readers see them;
// admins change them.
import { computed, reactive, ref, watch } from "vue";
import type { ProjectField, ProjectWorkflow, ProjectWorkflowKind } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { useLoad } from "@/lib/load";
import { listWorkflows, refusal, updateWorkflow, type ProjectAt } from "@/lib/projectCalls";

const props = defineProps<{ at: ProjectAt; fields: ProjectField[]; canAdmin: boolean }>();
const list = useLoad(
  () => `${props.at.owner}/${props.at.project_number}`,
  () => listWorkflows(props.at),
);

const ABOUT: Record<ProjectWorkflowKind, { name: string; what: string }> = {
  item_added: { name: "Item added to project", what: "An item added sets a field." },
  item_closed: { name: "Item closed", what: "An issue or pull request closed sets a field." },
  pull_merged: { name: "Pull request merged", what: "A merged pull request sets a field." },
  item_reopened: { name: "Item reopened", what: "An issue or pull request reopened sets a field." },
  auto_add: { name: "Auto-add to project", what: "Issues and pull requests of a repo that match a filter are added as they are opened or labelled." },
  auto_archive: { name: "Auto-archive items", what: "Items that match a filter are archived, once an hour." },
  status_closes: { name: "Status sets closed", what: "Setting one of these options closes the issue, for someone who may close it. Hagane's own: GitLab's statuses work so." },
};
const selects = computed(() => props.fields.filter((f) => f.data_type === "single_select"));

// Each workflow's form, from what it is now.
const forms = reactive<Record<string, { field: string; value: string; values: string[]; repository: string; filter: string }>>({});
watch(
  () => list.data,
  (ws) => {
    for (const w of ws ?? []) {
      const f = props.fields.find((x) => x.id === w.field_id);
      forms[w.kind] = { field: f?.id ?? "", value: w.value ?? "", values: [...w.values], repository: w.repository ?? "", filter: w.filter };
    }
  },
  { immediate: true },
);
const optionsOf = (fieldId: string) => props.fields.find((f) => f.id === fieldId)?.options ?? [];

const busy = ref("");
const errors = reactive<Record<string, string>>({});
const saved = ref("");
// A refused switch shows as it was.
async function toggle(w: ProjectWorkflow, e: Event) {
  const box = e.target as HTMLInputElement;
  await save(w, box.checked);
  box.checked = list.data?.find((x) => x.kind === w.kind)?.enabled ?? w.enabled;
}
async function save(w: ProjectWorkflow, enabled = w.enabled) {
  const f = forms[w.kind]!;
  busy.value = w.kind;
  errors[w.kind] = "";
  saved.value = "";
  const body =
    w.kind === "auto_add"
      ? { enabled, repository: f.repository.trim(), filter: f.filter.trim() }
      : w.kind === "auto_archive"
        ? { enabled, filter: f.filter.trim() }
        : w.kind === "status_closes"
          ? { enabled, ...(f.field ? { field: f.field } : {}), values: f.values }
          : { enabled, ...(f.field ? { field: f.field } : {}), ...(f.value ? { value: f.value } : {}) };
  try {
    const out = await updateWorkflow(props.at, w.kind, body);
    const k = list.data!.findIndex((x) => x.kind === w.kind);
    list.data![k] = out;
    saved.value = w.kind;
  } catch (e) {
    errors[w.kind] = refusal(e);
  } finally {
    busy.value = "";
  }
}
</script>

<template>
  <section class="stack" aria-labelledby="pw-head">
    <h2 id="pw-head" class="h-section">Workflows</h2>
    <p v-if="!canAdmin" class="small muted">Only the project's admins change its workflows.</p>
    <ErrorState v-if="list.error" :error="list.error" />
    <Loading v-else-if="!list.data" />
    <ul v-else class="box list">
      <li v-for="w in list.data" :key="w.kind" class="box-row workflow">
        <div class="line">
          <label class="choice">
            <input type="checkbox" :checked="w.enabled" :disabled="!canAdmin || busy === w.kind" @change="toggle(w, $event)" />
            <span>
              <strong>{{ ABOUT[w.kind].name }}</strong>
              <span class="help small">{{ ABOUT[w.kind].what }}</span>
            </span>
          </label>
          <span class="tag tag-outline small">{{ w.enabled ? "On" : "Off" }}</span>
        </div>
        <form v-if="forms[w.kind]" class="field-row settings" @submit.prevent="save(w)">
          <fieldset class="field-row bare" :disabled="!canAdmin || busy === w.kind">
            <template v-if="w.kind === 'auto_add'">
              <label :for="`pw-repo-${w.kind}`">Repository</label>
              <input :id="`pw-repo-${w.kind}`" v-model="forms[w.kind]!.repository" class="input input-small" placeholder="owner/name" maxlength="140" spellcheck="false" />
              <label :for="`pw-filter-${w.kind}`">Filter</label>
              <input :id="`pw-filter-${w.kind}`" v-model="forms[w.kind]!.filter" class="input input-small grow" placeholder="is:issue label:bug" maxlength="1024" spellcheck="false" />
            </template>
            <template v-else-if="w.kind === 'auto_archive'">
              <label :for="`pw-filter-${w.kind}`">Filter</label>
              <input :id="`pw-filter-${w.kind}`" v-model="forms[w.kind]!.filter" class="input input-small grow" placeholder="is:closed updated:<@today-2w" maxlength="1024" spellcheck="false" />
            </template>
            <template v-else>
              <label :for="`pw-field-${w.kind}`">Field</label>
              <select :id="`pw-field-${w.kind}`" v-model="forms[w.kind]!.field" class="input input-small">
                <option v-for="f in selects" :key="f.id" :value="f.id">{{ f.name }}</option>
              </select>
              <template v-if="w.kind === 'status_closes'">
                <span class="small">closes when set to</span>
                <label v-for="o in optionsOf(forms[w.kind]!.field)" :key="o.id" class="choice small">
                  <input v-model="forms[w.kind]!.values" type="checkbox" :value="o.name" />
                  <span>{{ o.name }}</span>
                </label>
              </template>
              <template v-else>
                <label :for="`pw-value-${w.kind}`">sets</label>
                <select :id="`pw-value-${w.kind}`" v-model="forms[w.kind]!.value" class="input input-small">
                  <option v-for="o in optionsOf(forms[w.kind]!.field)" :key="o.id" :value="o.name">{{ o.name }}</option>
                </select>
              </template>
            </template>
            <button v-if="canAdmin" type="submit" class="btn btn-small">Save</button>
          </fieldset>
        </form>
        <p v-if="w.kind === 'auto_add' && w.skipped" class="small text-attention skipped">
          It passed over {{ w.skipped }} issue{{ w.skipped === 1 ? "" : "s" }} because the project was full<template v-if="w.skipped_at">, last <RelTime :at="w.skipped_at" /></template>.
          Archive or remove items to make room.
        </p>
        <p v-if="errors[w.kind]" class="text-danger small" role="alert">{{ errors[w.kind] }}</p>
        <p v-if="saved === w.kind" class="small text-success" role="status">Saved.</p>
      </li>
    </ul>
    <p class="small muted">The filters of auto-add and auto-archive take is:, label:, assignee:, author:, milestone:, type:, updated: and the project's select, text and number fields, but not @me or @current: they run as no one, every day.</p>
  </section>
</template>

<style scoped>
.list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.workflow {
  flex-direction: column;
  align-items: stretch;
}

.line {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: var(--space-2);
}

.settings {
  padding-left: 22px;
}

.skipped {
  margin: 0;
  padding-left: 22px;
}

.bare {
  margin: 0;
  padding: 0;
  border: 0;
  flex: 1;
}

.grow {
  flex: 1;
  min-width: 12rem;
}

.input-small {
  height: var(--control-height-small);
  padding: 0 8px;
}
</style>
