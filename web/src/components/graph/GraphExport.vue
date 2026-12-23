<script setup lang="ts">
// Downloading a branch's whole graph (exportGraph) in a format another
// tool reads. A plain link, so a large graph streams to disk; the server
// always sends it as an attachment.
import { computed, ref } from "vue";
import Icon from "@/components/Icon.vue";
import type { RepoRef } from "@/lib/links";

const props = defineProps<{ repo: RepoRef; gitRef: string }>();

const FORMATS = [
  { id: "graphml", label: "GraphML (Gephi, yEd)" },
  { id: "json", label: "JSON" },
  { id: "cypher", label: "Cypher (Neo4j)" },
  { id: "obsidian", label: "Obsidian vault (zip)" },
  { id: "canvas", label: "Obsidian canvas" },
  { id: "wiki", label: "Markdown wiki (zip)" },
  { id: "svg", label: "SVG drawing" },
] as const;
const format = ref<(typeof FORMATS)[number]["id"]>("graphml");
const synthetic = ref(false);
const href = computed(() => {
  const q = new URLSearchParams({ format: format.value });
  if (props.gitRef) q.set("ref", props.gitRef);
  if (synthetic.value) q.set("synthetic", "true");
  return `/api/ui/repos/${encodeURIComponent(props.repo.owner)}/${encodeURIComponent(props.repo.repo)}/graph/export?${q}`;
});
</script>

<template>
  <div class="export">
    <label for="graph-export-format" class="small muted">Download as</label>
    <select id="graph-export-format" v-model="format" class="input">
      <option v-for="f in FORMATS" :key="f.id" :value="f.id">{{ f.label }}</option>
    </select>
    <label class="small muted synth" title="The analytics' change pairs, similarity and document links">
      <input v-model="synthetic" type="checkbox" /> With inferred links
    </label>
    <a :href="href" class="btn btn-small" download><Icon name="download" />Download</a>
  </div>
</template>

<style scoped>
.export {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

.synth {
  display: inline-flex;
  align-items: center;
  gap: var(--space-1);
}
</style>
