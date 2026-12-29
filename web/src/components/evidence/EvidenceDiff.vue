<script setup lang="ts">
// What changed between two Markdown versions of a piece of evidence, line
// by line (lib/evidence.ts lineDiff), older on the left numbers. Too
// different to diff, it says so.
import { computed } from "vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { lineDiff } from "@/lib/evidence";
import { getVersion, type At } from "@/lib/evidenceCalls";
import { useLoad } from "@/lib/load";

const props = defineProps<{ at: At; pull: boolean; number: number; a: number; b: number }>();
const emit = defineEmits<{ close: [] }>();
const both = useLoad(
  () => `${props.at.owner}/${props.at.repo}#${props.at.number}/${props.number}@${props.a}..${props.b}`,
  () => Promise.all([getVersion(props.at, props.pull, props.number, props.a), getVersion(props.at, props.pull, props.number, props.b)]),
);
const rows = computed(() => (both.data ? lineDiff(both.data[0].body ?? "", both.data[1].body ?? "") : undefined));
const counts = computed(() => ({
  add: rows.value?.filter((r) => r.kind === "add").length ?? 0,
  del: rows.value?.filter((r) => r.kind === "del").length ?? 0,
}));
const mark = { context: " ", add: "+", del: "−" } as const;
</script>

<template>
  <section class="box" aria-labelledby="ev-diff">
    <header class="box-header head">
      <h3 id="ev-diff" class="h-sub">Version {{ a }} → version {{ b }}</h3>
      <span v-if="rows?.length" class="small"><span class="n-add">+{{ counts.add }}</span> <span class="n-del">−{{ counts.del }}</span></span>
      <span class="spacer" />
      <button type="button" class="btn btn-small icon-btn" aria-label="Close the comparison" @click="emit('close')"><Icon name="x" /></button>
    </header>
    <ErrorState v-if="both.error" :error="both.error" />
    <Loading v-else-if="!both.data" />
    <p v-else-if="!rows" class="box-empty">These versions are too different to compare line by line.</p>
    <p v-else-if="!rows.length" class="box-empty">The two versions say the same.</p>
    <div v-else class="code-scroll">
      <table class="code-table diff">
        <tbody>
          <template v-for="(r, k) in rows" :key="k">
            <tr v-if="r.kind === 'hunk'" class="hunk">
              <td class="code-num" colspan="2" />
              <td class="code-line">{{ r.header }}</td>
            </tr>
            <tr v-else-if="r.kind !== 'note'" :class="r.kind">
              <td class="code-num">{{ r.oldLine ?? "" }}</td>
              <td class="code-num">{{ r.newLine ?? "" }}</td>
              <td class="code-line"><span class="mark" aria-hidden="true">{{ mark[r.kind] }}</span>{{ r.text }}</td>
            </tr>
          </template>
        </tbody>
      </table>
    </div>
  </section>
</template>

<style scoped>
.head {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.h-sub {
  margin: 0;
  font-size: var(--font-size-ui-sm);
  font-weight: var(--font-weight-semibold);
}

.spacer {
  flex: 1;
}

.icon-btn {
  padding: 0 6px;
}

.code-scroll {
  overflow-x: auto;
  background: var(--color-surface-page);
  border-radius: 0 0 var(--radius-default) var(--radius-default);
}

.diff .code-num {
  min-width: 40px;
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

tr.hunk td {
  background: var(--color-diff-hunk-bg);
  color: var(--color-diff-hunk-text);
}

.n-add {
  color: var(--color-diff-stat-add);
}

.n-del {
  color: var(--color-diff-stat-del);
}
</style>
