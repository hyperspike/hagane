<script setup lang="ts">
// One file of a diff: a header with the change counts, then the unified
// patch with old and new line numbers.
import { computed, ref } from "vue";
import type { FileDiff, FileStat } from "@/api/types";
import { parsePatch } from "@/lib/diff";
import type { RepoRef } from "@/lib/links";
import { blobLink } from "@/lib/links";
import DiffStat from "./DiffStat.vue";
import CodeRuns from "./CodeRuns.vue";
import Icon from "./Icon.vue";

const props = defineProps<{ repo: RepoRef; file: FileDiff | FileStat; headId: string; id?: string }>();
const open = ref(true);
const patch = computed(() => ("patch" in props.file ? props.file.patch : undefined));
const rows = computed(() => (patch.value ? parsePatch(patch.value) : []));
// The server's runs are one per patch line, as are the rows; else none.
const runs = computed(() => {
  const hl = "highlight" in props.file ? props.file.highlight : undefined;
  return hl && hl.length === rows.value.length ? hl : undefined;
});
const statusLabel: Record<FileStat["status"], string> = {
  added: "Added",
  deleted: "Deleted",
  modified: "Modified",
  renamed: "Renamed",
  copied: "Copied",
  type_changed: "Type changed",
};
</script>

<template>
  <section :id="id" class="box diff-file">
    <header class="box-header file-head" :class="{ collapsed: !open }">
      <button type="button" class="toggle" :aria-expanded="open" :aria-label="open ? 'Collapse file' : 'Expand file'" @click="open = !open">
        <Icon :name="open ? 'chevron-down' : 'chevron-right'" />
      </button>
      <DiffStat :additions="file.additions" :deletions="file.deletions" />
      <span class="path mono ellipsis">
        <template v-if="file.old_path && file.old_path !== file.path">{{ file.old_path }} → </template>{{ file.path }}
      </span>
      <span v-if="file.status !== 'modified'" class="tag">{{ statusLabel[file.status] }}</span>
      <span class="spacer" />
      <RouterLink v-if="file.status !== 'deleted'" :to="blobLink(repo, headId, file.path)" class="btn btn-small">View file</RouterLink>
    </header>
    <div v-if="open" class="diff-body">
      <p v-if="file.binary" class="box-empty">Binary file not shown.</p>
      <p v-else-if="'patch_truncated' in file && file.patch_truncated" class="box-empty">This diff is too large to show.</p>
      <p v-else-if="!patch" class="box-empty">{{ file.status === "renamed" ? "File renamed without changes." : "No changes to show." }}</p>
      <div v-else class="code-scroll">
        <table class="code-table diff">
          <tbody>
            <template v-for="(r, i) in rows" :key="i">
              <tr v-if="r.kind === 'hunk'" class="hunk">
                <td class="code-num" colspan="2" />
                <td class="code-line">{{ r.header }}</td>
              </tr>
              <tr v-else-if="r.kind === 'note'" class="note">
                <td class="code-num" colspan="2" />
                <td class="code-line">{{ r.text }}</td>
              </tr>
              <tr v-else :class="r.kind">
                <td class="code-num">{{ r.oldLine }}</td>
                <td class="code-num">{{ r.newLine }}</td>
                <td class="code-line"><span class="mark" aria-hidden="true">{{ r.kind === "add" ? "+" : r.kind === "del" ? "-" : " " }}</span><span class="sr-only">{{ r.kind === "add" ? "Added: " : r.kind === "del" ? "Removed: " : "" }}</span><CodeRuns :text="r.text" :runs="runs?.[i]" /></td>
              </tr>
            </template>
          </tbody>
        </table>
      </div>
    </div>
  </section>
</template>

<style scoped>
.file-head {
  position: sticky;
  top: 0;
  z-index: 1;
}

.file-head.collapsed {
  border-bottom: 0;
  border-radius: var(--radius-default);
}

.toggle {
  padding: 2px;
  border: 0;
  background: none;
  color: var(--color-text-secondary);
  cursor: pointer;
}

.path {
  font-size: var(--font-size-sm);
  font-weight: var(--font-weight-regular);
}

.diff-body {
  background: var(--color-surface-page);
  border-radius: 0 0 var(--radius-default) var(--radius-default);
}

.diff .code-num {
  min-width: 50px;
  padding: 0 8px !important;
}

.mark {
  display: inline-block;
  width: 2ch;
  user-select: none;
}

tr.add td {
  background: var(--color-diff-add-line);
}

tr.del td {
  background: var(--color-diff-del-line);
}

tr.hunk td,
tr.note td {
  background: var(--color-diff-hunk-bg);
  color: var(--color-diff-hunk-text);
}

.code-scroll {
  overflow-x: auto;
}
</style>
