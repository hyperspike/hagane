<script setup lang="ts">
// A field for Markdown that completes @people and @org/teams who can read
// the repo, and #issues in it. The list is under the field: arrows move,
// Enter or Tab picks, Escape closes it.
import { nextTick, onBeforeUnmount, ref, useId } from "vue";
import { api } from "@/api/client";
import { complete, trigger, type Trigger } from "@/lib/complete";
import { call } from "@/lib/load";
import { useRepo } from "@/lib/repo";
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
</script>

<template>
  <div class="wrap">
    <textarea
      v-bind="$attrs"
      ref="field"
      v-model="text"
      class="input"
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
</template>

<style scoped>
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
