<script setup lang="ts">
// A file's declarations from its branch's code graph (the file node's
// contains edges), by line: each jumps to its line, and links to its page
// in the Graph tab. The one holding the selected line (#L<n>) is marked.
// The graph can trail the branch, so lines may be off: it says when.
import { computed, ref } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import type { RepoRef } from "@/lib/links";
import Icon from "@/components/Icon.vue";
import { kindLabel } from "@/lib/graph";
import { graphNodeLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";

const props = defineProps<{ repo: RepoRef; gitRef: string; path: string; graphCommit: string; fileCommit: string }>();
const route = useRoute();
const outline = useLoad(
  () => `${props.repo.owner}/${props.repo.repo}@${props.gitRef}:${props.path}`,
  () =>
    call(
      api.GET("/repos/{owner}/{repo}/graph/nodes/{key}/neighbors", {
        params: { path: { ...props.repo, key: props.path }, query: { ref: props.gitRef, direction: "out", edge_kind: ["contains"], limit: 200 } },
      }),
    ),
);
const symbols = computed(() =>
  (outline.data?.neighbors ?? [])
    .map((n) => n.node)
    .filter((n) => n.file === props.path && n.start_line)
    .sort((a, b) => a.start_line! - b.start_line! || a.name.localeCompare(b.name)),
);
const filter = ref("");
const shown = computed(() => {
  const f = filter.value.trim().toLowerCase();
  return f ? symbols.value.filter((s) => s.name.toLowerCase().includes(f)) : symbols.value;
});
const line = computed(() => Number(/^#L(\d+)$/.exec(route.hash)?.[1] ?? 0));
// The innermost declaration holding the selected line.
const current = computed(() => {
  let best: (typeof symbols.value)[number] | undefined;
  for (const s of symbols.value)
    if (line.value >= s.start_line! && line.value <= (s.end_line ?? s.start_line!) && (!best || s.start_line! >= best.start_line!)) best = s;
  return best?.key;
});
const SHORT: Record<string, string> = { function: "fn", method: "m", struct: "struct", interface: "iface", class: "class", variable: "var", constant: "const", type_alias: "type" };
const behind = computed(() => !!outline.data && props.fileCommit !== "" && outline.data.commit_id !== props.fileCommit);
</script>

<template>
  <aside class="box outline" aria-labelledby="outline-h">
    <header class="box-header">
      <h2 id="outline-h" class="h">Symbols</h2>
      <span v-if="symbols.length" class="counter">{{ symbols.length }}</span>
      <span class="spacer" />
      <slot name="close" />
    </header>
    <p v-if="outline.error" class="box-empty small">The graph has no symbols for this file.</p>
    <p v-else-if="outline.loading && !outline.data" class="box-empty small">Loading…</p>
    <p v-else-if="!symbols.length" class="box-empty small">No declarations in the graph for this file.</p>
    <template v-else>
      <div v-if="symbols.length > 12" class="find">
        <label for="outline-find" class="sr-only">Filter symbols</label>
        <input id="outline-find" v-model="filter" class="input input-small" placeholder="Filter symbols" autocomplete="off" spellcheck="false" />
      </div>
      <p v-if="behind" class="small muted note">
        From the graph at <span class="mono">{{ graphCommit.slice(0, 7) || outline.data!.commit_id.slice(0, 7) }}</span>: lines may have moved since.
      </p>
      <ul class="list">
        <li v-for="s in shown" :key="s.key" class="sym" :class="{ on: s.key === current }">
          <span class="kind mono" :title="kindLabel(s.kind)">{{ SHORT[s.kind] ?? kindLabel(s.kind) }}</span>
          <RouterLink :to="{ hash: `#L${s.start_line}` }" class="name link-plain ellipsis" :title="s.qualified_name || s.name">{{ s.name }}</RouterLink>
          <span class="muted small mono">{{ s.start_line }}</span>
          <RouterLink :to="graphNodeLink(repo, s.key, gitRef)" class="graph-link" :aria-label="`${s.name} in the graph`" title="In the graph">
            <Icon name="graph" :size="12" />
          </RouterLink>
        </li>
        <li v-if="!shown.length" class="box-empty small">Nothing matches.</li>
      </ul>
    </template>
  </aside>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.outline {
  position: sticky;
  top: var(--space-3);
  max-height: calc(100vh - 2 * var(--space-3));
  display: flex;
  flex-direction: column;
  overflow: hidden;
}

.find {
  padding: var(--space-2);
  border-bottom: var(--border-width) solid var(--color-border-subtle);
}

.find .input {
  width: 100%;
}

.input-small {
  height: var(--control-height-small);
  padding: 0 8px;
}

.note {
  margin: 0;
  padding: var(--space-2) var(--space-3);
  border-bottom: var(--border-width) solid var(--color-border-subtle);
}

.list {
  list-style: none;
  margin: 0;
  padding: var(--space-1) 0;
  overflow-y: auto;
}

.sym {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  padding: 3px var(--space-3);
  font-size: var(--font-size-small);
}

.sym:hover,
.sym.on {
  background: var(--color-surface-inset);
}

.sym.on .name {
  font-weight: var(--font-weight-semibold);
}

.kind {
  flex: none;
  width: 3.2em;
  color: var(--color-text-muted);
  font-size: 11px;
}

.name {
  flex: 1;
  min-width: 0;
}

.graph-link {
  flex: none;
  color: var(--color-text-muted);
  opacity: 0;
}

.sym:hover .graph-link,
.sym.on .graph-link,
.graph-link:focus-visible {
  opacity: 1;
}
</style>
