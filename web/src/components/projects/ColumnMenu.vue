<script setup lang="ts">
// A board column's menu, for those who may write to the project: rename
// it, change its colour and description, move it left or right (the
// keyboard's way to reorder), set this view's limit (soft, a warning, or
// hard, which blocks cards beyond it), hide it from this
// view, or delete it. Only a select field's options are renamed, moved and
// deleted here; an iteration's are in the field's settings, and "No
// <field>" is no option at all. Deleting asks first, saying how many items
// lose their value.
import { nextTick, onMounted, ref } from "vue";
import type { IssueTypeColor } from "@/api/types";
import Icon from "@/components/Icon.vue";
import { projectSettingsLink } from "@/lib/links";
import { COLOR_NAMES, COLORS } from "@/lib/planning";
import type { ProjectAt } from "@/lib/projectCalls";

const props = defineProps<{
  at: ProjectAt;
  name: string;
  fieldName: string;
  color?: string | undefined;
  description?: string | undefined;
  /** A select's option: renamed, moved and deleted here. */
  option: boolean;
  /** An iteration: its own settings say the rest. */
  iteration: boolean;
  limit?: number | undefined;
  /** Whether the limit blocks cards beyond it. */
  hard?: boolean | undefined;
  count: number;
  canLeft: boolean;
  canRight: boolean;
  /** Whether it is the field's last option, which a select keeps. */
  last: boolean;
  busy: boolean;
  taken: (name: string) => boolean;
}>();
const emit = defineEmits<{
  close: [];
  change: [c: { name: string; color: IssueTypeColor; description: string }];
  limit: [n: number | null, hard: boolean];
  hide: [];
  move: [by: -1 | 1];
  remove: [];
}>();

type Pane = "menu" | "edit" | "limit" | "delete";
const pane = ref<Pane>("menu");
const name = ref(props.name);
const color = ref<IssueTypeColor>((props.color as IssueTypeColor) || "gray");
const description = ref(props.description ?? "");
const limit = ref(props.limit ? String(props.limit) : "");
const hard = ref(props.hard === true);
const root = ref<HTMLElement | null>(null);
const uid = Math.random().toString(36).slice(2, 8);

function show(p: Pane) {
  pane.value = p;
  void nextTick(() => root.value?.querySelector<HTMLElement>("input, select, button:not(:disabled), a")?.focus());
}
onMounted(() => show("menu"));
function saveEdit() {
  const n = name.value.trim();
  if (!n || props.taken(n)) return;
  emit("change", { name: n, color: color.value, description: description.value.trim() });
}
function saveLimit() {
  const n = limit.value.trim() === "" ? null : Number(limit.value);
  if (n !== null && (!Number.isInteger(n) || n < 1 || n > 10000)) return;
  emit("limit", n, n !== null && hard.value);
}
function key(e: KeyboardEvent) {
  if (e.key === "Escape") {
    e.preventDefault();
    emit("close");
  }
}
</script>

<template>
  <div ref="root" class="column-menu" role="dialog" :aria-label="`The ${name} column`" @keydown="key">
    <ul v-if="pane === 'menu'" class="items">
      <li v-if="option"><button type="button" class="item" @click="show('edit')"><Icon name="pencil" />Rename, colour, description</button></li>
      <li><button type="button" class="item" @click="show('limit')"><Icon name="alert" />{{ props.limit ? `Limit: ${props.limit}${props.hard ? ", hard" : ""}` : "Set a limit" }}</button></li>
      <li v-if="option">
        <button type="button" class="item" :disabled="!canLeft || busy" @click="emit('move', -1)"><Icon name="arrow-left" />Move left</button>
      </li>
      <li v-if="option">
        <button type="button" class="item" :disabled="!canRight || busy" @click="emit('move', 1)"><Icon name="arrow-right" />Move right</button>
      </li>
      <li><button type="button" class="item" :disabled="busy" @click="emit('hide')"><Icon name="eye-closed" />Hide from this view</button></li>
      <li v-if="iteration">
        <RouterLink class="item" :to="projectSettingsLink(at.owner, at.project_number, 'fields')"><Icon name="gear" />Iteration settings</RouterLink>
      </li>
      <li v-if="option">
        <button type="button" class="item text-danger" :disabled="last || busy" :title="last ? `${fieldName} keeps one option at least` : undefined" @click="show('delete')">
          <Icon name="trash" />Delete
        </button>
      </li>
    </ul>

    <form v-else-if="pane === 'edit'" class="pane" @submit.prevent="saveEdit">
      <div class="field">
        <label :for="`cm-name-${uid}`">Name</label>
        <input :id="`cm-name-${uid}`" v-model="name" class="input input-small" maxlength="50" required />
        <span v-if="name.trim() && taken(name)" class="small text-danger">{{ fieldName }} has an option of that name.</span>
      </div>
      <div class="field">
        <label :for="`cm-color-${uid}`">Colour</label>
        <span class="field-row">
          <span class="dot" :style="{ background: COLORS[color] }" aria-hidden="true" />
          <select :id="`cm-color-${uid}`" v-model="color" class="input input-small">
            <option v-for="c in COLOR_NAMES" :key="c" :value="c">{{ c }}</option>
          </select>
        </span>
      </div>
      <div class="field">
        <label :for="`cm-desc-${uid}`">Description</label>
        <input :id="`cm-desc-${uid}`" v-model="description" class="input input-small" maxlength="255" />
      </div>
      <div class="field-row">
        <button type="submit" class="btn btn-small btn-primary" :disabled="busy || !name.trim() || taken(name)">Save</button>
        <button type="button" class="btn btn-small" @click="show('menu')">Back</button>
      </div>
    </form>

    <form v-else-if="pane === 'limit'" class="pane" @submit.prevent="saveLimit">
      <div class="field">
        <label :for="`cm-limit-${uid}`">Limit in this view</label>
        <input :id="`cm-limit-${uid}`" v-model="limit" class="input input-small" type="number" min="1" max="10000" step="1" placeholder="None" />
        <span :id="`cm-limit-note-${uid}`" class="small muted">
          {{ hard ? "A card beyond this is refused, on the board and everywhere else people and agents set it." : "More than this shows as a warning; nothing is refused." }}
        </span>
      </div>
      <label class="field-row small">
        <input v-model="hard" type="checkbox" :aria-describedby="`cm-limit-note-${uid}`" />
        Block cards beyond the limit
      </label>
      <div class="field-row">
        <button type="submit" class="btn btn-small btn-primary" :disabled="busy">Save</button>
        <button v-if="props.limit" type="button" class="btn btn-small" :disabled="busy" @click="emit('limit', null, false)">No limit</button>
        <button type="button" class="btn btn-small" @click="show('menu')">Back</button>
      </div>
    </form>

    <div v-else class="pane" role="alertdialog" :aria-label="`Delete ${name}?`">
      <p class="small">
        Delete <strong>{{ name }}</strong> from {{ fieldName }}?
        {{ count === 1 ? "1 item you can see loses" : `${count} items you can see lose` }} this value, as do any you can't see. Every view loses the column.
      </p>
      <div class="field-row">
        <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="emit('remove')">Delete</button>
        <button type="button" class="btn btn-small" @click="show('menu')">Keep it</button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.column-menu {
  position: absolute;
  top: calc(100% + 2px);
  right: var(--space-2);
  z-index: 20;
  width: 260px;
  padding: var(--space-1) 0;
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
  background: var(--color-surface-box-body);
  box-shadow: 0 8px 24px rgba(0, 0, 0, 0.15);
}

.items {
  margin: 0;
  padding: 0;
  list-style: none;
}

.item {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  width: 100%;
  padding: 6px var(--space-3);
  border: 0;
  background: none;
  color: var(--color-text-default);
  font: inherit;
  font-size: var(--font-size-ui-sm);
  text-align: left;
  text-decoration: none;
  cursor: pointer;
}

.item:hover:not(:disabled),
.item:focus-visible {
  background: var(--color-surface-inset);
}

.item:disabled {
  color: var(--color-text-muted);
  cursor: default;
}

.pane {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  margin: 0;
  padding: var(--space-2) var(--space-3);
}

.pane p {
  margin: 0;
}

.dot {
  width: 12px;
  height: 12px;
  border-radius: 50%;
  flex: none;
}

.input-small {
  height: var(--control-height-small);
  padding: 0 8px;
}
</style>
