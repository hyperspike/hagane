<script setup lang="ts">
// An item's details, beside the layout: its values of every field, for
// changing them; a draft's title and body, and making it an issue in a
// repo where the person may open issues; an issue's or pull request's
// title, assignees, labels and milestone, for those its repo lets change
// them (not the project: as on its page); archiving it, and taking it out
// of the project. Escape closes it.
import { computed, nextTick, onMounted, ref, watch } from "vue";
import type { ProjectItem } from "@/api/types";
import Icon from "@/components/Icon.vue";
import { convertItem, deleteItem, refusal, updateItem } from "@/lib/projectCalls";
import { setCell, type ProjectCtx } from "@/lib/projectPage";
import { BUILTIN, cellText, columnOf, editText, ISSUE_EDITS, issueEditable, shownValue, valueOf } from "@/lib/projects";
import IssueEditor from "./IssueEditor.vue";
import ItemTitle from "./ItemTitle.vue";
import ValueEditor from "./ValueEditor.vue";

const props = defineProps<{ ctx: ProjectCtx; item: ProjectItem; repos: string[] }>();
// The issue's own columns, each an editor where its viewer_can lets, else what it is.
const issueRows = computed(() => (props.item.content ? ISSUE_EDITS.map((k) => ({ k, name: BUILTIN[k]!, can: !props.ctx.project.closed && issueEditable(props.item, k), text: cellText(props.item, columnOf(k, [], [])) })) : []));
const anyIssueEdit = computed(() => issueRows.value.some((r) => r.can));
function issueFailed(m: string) {
  error.value = m;
}
const emit = defineEmits<{ close: []; changed: [it: ProjectItem]; removed: [id: string]; gone: [id: string] }>();
const busy = ref(false);
const error = ref("");
// Drawn again after a refusal, so an editor shows what is so, not what was tried.
const drawn = ref(0);
const title = ref("");
const body = ref("");
const repo = ref("");
const sure = ref(false);
watch(
  () => props.item,
  (it) => {
    title.value = it.draft?.title ?? "";
    body.value = it.draft?.body ?? "";
  },
  { immediate: true },
);
const head = ref<HTMLElement>();
onMounted(() => void nextTick(() => head.value?.focus()));
const draft = computed(() => props.item.content_type === "DraftIssue");

async function act(f: () => Promise<ProjectItem | void>) {
  busy.value = true;
  error.value = "";
  try {
    const it = await f();
    if (it) emit("changed", it);
  } catch (e) {
    error.value = refusal(e);
    drawn.value++;
  } finally {
    busy.value = false;
  }
}
const saveDraft = () => act(() => updateItem(props.ctx.at, props.item.id, { title: title.value.trim(), body: body.value }));
const convert = () => act(() => convertItem(props.ctx.at, props.item.id, repo.value.trim()));
const archive = (on: boolean) => act(() => updateItem(props.ctx.at, props.item.id, { archived: on }));
const set = (fieldId: string, raw: string) => act(() => setCell(props.ctx.at, props.item, columnOf(fieldId, props.ctx.fields, []), raw, props.ctx.issueDefs));
async function remove() {
  await act(async () => {
    await deleteItem(props.ctx.at, props.item.id);
    emit("removed", props.item.id);
  });
}
</script>

<template>
  <aside class="panel" role="dialog" aria-labelledby="ip-head" @keydown.escape="emit('close')">
    <header class="panel-head">
      <h2 id="ip-head" ref="head" class="h" tabindex="-1"><ItemTitle :item="item" where /></h2>
      <button type="button" class="btn btn-small icon-btn" aria-label="Close the details" @click="emit('close')"><Icon name="x" /></button>
    </header>
    <p v-if="error" class="text-danger small" role="alert">{{ error }}</p>
    <p v-if="item.archived" class="small notice"><Icon name="archive" /> Archived: it shows only among the archived items.</p>

    <form v-if="draft && ctx.canWrite" class="stack" @submit.prevent="saveDraft">
      <div class="field">
        <label for="ip-title">Title</label>
        <input id="ip-title" v-model="title" class="input" maxlength="256" required />
      </div>
      <div class="field">
        <label for="ip-body">Body</label>
        <textarea id="ip-body" v-model="body" class="input" rows="5" maxlength="65536" />
      </div>
      <div class="form-actions">
        <button type="submit" class="btn btn-small" :disabled="busy || !title.trim()">Save the draft</button>
      </div>
    </form>
    <p v-else-if="draft && item.draft?.body" class="draft-body small">{{ item.draft.body }}</p>

    <section v-if="item.content" class="stack" aria-labelledby="ip-issue">
      <h3 id="ip-issue" class="h-sub">{{ item.content.pull_request ? "Pull request" : "Issue" }}</h3>
      <p v-if="!anyIssueEdit" class="small muted">{{ ctx.project.closed ? "The project is closed." : "You can't change these on its repository." }} They change on its own page.</p>
      <dl class="values">
        <div v-for="r in issueRows" :key="r.k" class="value-row" :class="{ top: r.can && r.k !== 'title' && r.k !== 'milestone' }">
          <dt>
            <label v-if="r.can && (r.k === 'title' || r.k === 'milestone' || r.k === 'assignees')" :for="`ip-i-${r.k}`">{{ r.name }}</label>
            <span v-else>{{ r.name }}</span>
          </dt>
          <dd>
            <IssueEditor
              v-if="r.can"
              :id="`ip-i-${r.k}`"
              :key="r.k === 'title' ? `title:${item.content.title}` : r.k"
              :at="ctx.at"
              :item="item"
              :edit="r.k"
              @changed="(it) => emit('changed', it)"
              @gone="(id) => emit('gone', id)"
              @failed="issueFailed"
            />
            <span v-else>{{ r.text || "–" }}</span>
          </dd>
        </div>
      </dl>
    </section>

    <section class="stack" aria-labelledby="ip-fields">
      <h3 id="ip-fields" class="h-sub">Fields</h3>
      <dl class="values">
        <div v-for="f in ctx.fields" :key="f.id" class="value-row">
          <dt><label :for="`ip-f-${f.id}`">{{ f.name }}</label></dt>
          <dd>
            <ValueEditor
              v-if="ctx.canWrite"
              :id="`ip-f-${f.id}`"
              :key="`${f.id}:${editText(f, valueOf(item, f.id))}:${drawn}`"
              :kind="f.data_type"
              :label="f.name"
              :value="editText(f, valueOf(item, f.id))"
              :options="f.options"
              :iterations="f.configuration?.iterations"
              :completed="f.configuration?.completed_iterations"
              :disabled="busy"
              @set="(raw) => set(f.id, raw)"
            />
            <span v-else>{{ shownValue(valueOf(item, f.id)) || "–" }}</span>
          </dd>
        </div>
      </dl>
    </section>

    <form v-if="draft && ctx.canWrite" class="stack" @submit.prevent="convert">
      <h3 class="h-sub">Make it an issue</h3>
      <div class="field">
        <label for="ip-repo">Repository</label>
        <input id="ip-repo" v-model="repo" class="input" list="ip-repos" placeholder="owner/name" autocomplete="off" spellcheck="false" required />
        <datalist id="ip-repos">
          <option v-for="r in repos" :key="r" :value="r" />
        </datalist>
        <span class="help">A repo where you may open issues. The item keeps its values.</span>
      </div>
      <div class="form-actions">
        <button type="submit" class="btn btn-small" :disabled="busy || !/^[^/\s]+\/[^/\s]+$/.test(repo.trim())"><Icon name="issue-opened" />Make it an issue</button>
      </div>
    </form>

    <div v-if="ctx.canWrite" class="actions">
      <button type="button" class="btn btn-small" :disabled="busy" @click="archive(!item.archived)">
        <Icon :name="item.archived ? 'undo' : 'archive'" />{{ item.archived ? "Restore" : "Archive" }}
      </button>
      <template v-if="!sure">
        <button type="button" class="btn btn-small text-danger" :disabled="busy" @click="sure = true"><Icon name="trash" />Remove from the project</button>
      </template>
      <span v-else class="field-row small">
        {{ draft ? "The draft goes for good." : "The issue stays as it is." }}
        <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="remove">Remove</button>
        <button type="button" class="btn btn-small" @click="sure = false">Keep it</button>
      </span>
    </div>
  </aside>
</template>

<style scoped>
.panel {
  position: fixed;
  top: var(--layout-header-height);
  right: 0;
  bottom: 0;
  z-index: 20;
  width: min(420px, 100vw);
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
  padding: var(--space-4);
  overflow-y: auto;
  border-left: var(--border-width) solid var(--color-border-default);
  background: var(--color-surface-page);
  box-shadow: var(--shadow-overlay, 0 8px 24px rgb(0 0 0 / 20%));
}

.panel-head {
  display: flex;
  align-items: flex-start;
  gap: var(--space-2);
}

.h {
  flex: 1;
  margin: 0;
  font-size: var(--font-size-base);
}

.h:focus {
  outline: none;
}

.h-sub {
  margin: 0;
  font-size: var(--font-size-ui-sm);
  font-weight: var(--font-weight-semibold);
}

.values {
  margin: 0;
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.value-row {
  display: grid;
  grid-template-columns: 9rem 1fr;
  align-items: center;
  gap: var(--space-2);
}

.value-row.top {
  align-items: start;
}

.value-row dd {
  margin: 0;
  min-width: 0;
}

.draft-body {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}

.notice {
  display: flex;
  gap: var(--space-1);
  align-items: center;
}

.actions {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-2);
  padding-top: var(--space-3);
  border-top: var(--border-width) solid var(--color-border-subtle);
}

.icon-btn {
  padding: 0 6px;
}
</style>
