<script setup lang="ts">
// A field for Markdown that completes @people and @org/teams who can read
// the repo, and #issues in it. The list is under the field: arrows move,
// Enter or Tab picks, Escape closes it. Files are attached by the button,
// pasted or dropped, when the forge keeps them.
import { nextTick, onBeforeUnmount, ref, useId } from "vue";
import { api } from "@/api/client";
import { attachmentLimits, upload, type Limits } from "@/lib/attachments";
import Icon from "./Icon.vue";
import SavedReplyPicker from "./SavedReplyPicker.vue";
import { complete, trigger, type Trigger } from "@/lib/complete";
import { bytes } from "@/lib/format";
import { call } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { useRepo } from "@/lib/repo";
import { refusesWrites } from "@/lib/maintenance";
import { maintenance } from "@/lib/readonly";
import { session } from "@/lib/session";

defineOptions({ inheritAttrs: false });
const text = defineModel<string>({ required: true });
interface Option {
  pick: string;
  label: string;
  note: string;
}
const { ref: repo } = useRepo();
const field = ref<HTMLTextAreaElement>();
const options = ref<Option[]>([]);
const active = ref(0);
const list = useId();
let now: Trigger | undefined;
let seq = 0;
let timer: ReturnType<typeof setTimeout> | undefined;

async function find(t: Trigger): Promise<Option[]> {
  if (t.kind === "@") {
    const r = await call(api.GET("/repos/{owner}/{repo}/mentionable", { params: { path: repo.value, query: { q: t.term } } }));
    return r.items.map((m) => ({ pick: m.login, label: `@${m.login}`, note: m.kind === "user" ? m.name : [m.name, m.kind].filter(Boolean).join(" · ") }));
  }
  const words = t.term.replace(/[./-]+/g, " ").trim();
  const [exact, found] = await Promise.all([
    /^[1-9]\d{0,9}$/.test(t.term)
      ? call(api.GET("/repos/{owner}/{repo}/issues/{number}", { params: { path: { ...repo.value, number: Number(t.term) } } })).catch(() => undefined)
      : undefined,
    call(api.GET("/search/issues", { params: { query: { q: `repo:${repo.value.owner}/${repo.value.repo} ${words || "sort:updated"}`, limit: 6 } } })),
  ]);
  const out = [...(exact ? [exact] : []), ...found.items.filter((h) => h.number !== exact?.number)];
  return out.map((h) => ({ pick: String(h.number), label: `#${h.number}`, note: h.title }));
}

function close() {
  seq++;
  clearTimeout(timer);
  options.value = [];
  now = undefined;
}
function look() {
  const el = field.value;
  const t = el && session.user && el.selectionStart === el.selectionEnd ? trigger(el.value, el.selectionStart) : undefined;
  if (!t) return close();
  if (now && now.start === t.start && now.kind === t.kind && now.term === t.term) return;
  now = t;
  const mine = ++seq;
  clearTimeout(timer);
  timer = setTimeout(async () => {
    try {
      const got = await find(t);
      if (mine !== seq) return;
      options.value = got;
      active.value = 0;
    } catch {
      if (mine === seq) options.value = []; // an aid: typing goes on without it
    }
  }, 150);
}
async function pick(o: Option) {
  const el = field.value;
  if (!el || !now) return;
  const r = complete(el.value, el.selectionStart, now, o.pick);
  close();
  text.value = r.text;
  await nextTick();
  el.focus();
  el.setSelectionRange(r.caret, r.caret);
}
function onKey(e: KeyboardEvent) {
  const n = options.value.length;
  if (!n || e.isComposing) return;
  if (e.key === "ArrowDown") active.value = (active.value + 1) % n;
  else if (e.key === "ArrowUp") active.value = (active.value + n - 1) % n;
  else if (e.key === "Enter" || e.key === "Tab") void pick(options.value[active.value]!);
  else if (e.key === "Escape") options.value = []; // until the text changes
  else return;
  e.preventDefault();
  e.stopPropagation();
}
onBeforeUnmount(close);

const limits = ref<Limits>();
if (session.user) attachmentLimits(repo.value).then((l) => (limits.value = l), () => undefined);
const picker = ref<HTMLInputElement>();
const uploading = ref("");
const error = ref("");
const dragging = ref(false);
async function attach(files: File[]) {
  const max = limits.value?.max_bytes ?? 0;
  if (!files.length || uploading.value) return;
  error.value = "";
  try {
    for (const f of files) {
      if (f.size > max) throw new Error(`${f.name} is over ${bytes(max)}.`);
      uploading.value = f.name;
      insert(await upload(repo.value, f));
      await nextTick();
    }
  } catch (e) {
    error.value = e instanceof Error && e.constructor === Error ? e.message : failure(e);
  } finally {
    uploading.value = "";
  }
}
/** Puts s at the caret, set off from the words around it. */
function insert(s: string) {
  const at = field.value?.selectionStart ?? text.value.length;
  const head = text.value.slice(0, at);
  const now = `${head}${head && !/\s$/.test(head) ? " " : ""}${s}\n`;
  text.value = now + text.value.slice(at);
  void nextTick(() => field.value?.setSelectionRange(now.length, now.length));
}
const takes = (d: DataTransfer | null) => !!limits.value?.enabled && !!d?.types.includes("Files");
function onPaste(e: ClipboardEvent) {
  // A spreadsheet's cells come as text and a picture of them: keep the text.
  if (!takes(e.clipboardData) || e.clipboardData!.types.includes("text/plain")) return;
  e.preventDefault();
  void attach([...e.clipboardData!.files]);
}
function onDrag(e: DragEvent) {
  if (!takes(e.dataTransfer)) return;
  e.preventDefault();
  dragging.value = true;
}
function onDrop(e: DragEvent) {
  dragging.value = false;
  if (!takes(e.dataTransfer)) return;
  e.preventDefault();
  void attach([...e.dataTransfer!.files]);
}
function onPick(e: Event) {
  const el = e.target as HTMLInputElement;
  void attach([...(el.files ?? [])]);
  el.value = "";
}
</script>

<template>
  <div class="whole">
  <div class="wrap" :class="{ dragging }" @dragover="onDrag" @dragleave="dragging = false" @drop="onDrop">
    <textarea
      v-bind="$attrs"
      ref="field"
      v-model="text"
      class="input"
      :readonly="refusesWrites(maintenance) || undefined"
      :title="refusesWrites(maintenance) ? 'Changes are paused while Hagane is in maintenance.' : undefined"
      role="combobox"
      aria-autocomplete="list"
      aria-multiline="true"
      :aria-expanded="options.length > 0"
      :aria-controls="list"
      :aria-activedescendant="options.length ? `${list}-${active}` : undefined"
      @input="look"
      @click="look"
      @keydown="onKey"
      @blur="close"
      @paste="onPaste"
    />
    <ul v-show="options.length" :id="list" class="options" role="listbox" aria-label="Suggestions">
      <li
        v-for="(o, i) in options"
        :id="`${list}-${i}`"
        :key="o.pick"
        role="option"
        :aria-selected="i === active"
        :class="{ active: i === active }"
        @mousedown.prevent="pick(o)"
        @mousemove="active = i"
      >
        <strong>{{ o.label }}</strong> <span class="note">{{ o.note }}</span>
      </li>
    </ul>
  </div>
  <div v-if="session.user" class="files">
    <SavedReplyPicker v-if="session.user.kind === 'user'" @pick="insert" />
    <template v-if="limits?.enabled">
    <input ref="picker" type="file" multiple hidden @change="onPick" />
    <button type="button" class="btn btn-small" :disabled="!!uploading" @click="picker?.click()"><Icon name="paperclip" />Attach files</button>
    </template>
    <span role="status" class="note small">{{ uploading ? `Uploading ${uploading}…` : "" }}</span>
    <span v-if="error" role="alert" class="text-danger small">{{ error }}</span>
  </div>
  </div>
</template>

<style scoped>
.whole {
  width: 100%;
}

.dragging .input {
  outline: 2px dashed var(--color-accent-bg);
}

.files {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
  margin-top: var(--space-2);
}

.wrap {
  position: relative;
  width: 100%;
}

.wrap .input {
  display: block;
  width: 100%;
}

.options {
  position: absolute;
  z-index: 20;
  top: calc(100% + 2px);
  left: 0;
  width: min(420px, 100%);
  margin: 0;
  padding: var(--space-1) 0;
  list-style: none;
  background: var(--color-surface-page);
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
  box-shadow: var(--shadow-popover);
}

.options li {
  padding: 4px var(--space-3);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  cursor: pointer;
}

.options .active {
  background: var(--color-surface-inset);
}

.note {
  color: var(--color-text-secondary);
}
</style>
