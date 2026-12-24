<script setup lang="ts">
// A CSV or TSV file as a table: its first row the header, numbered rows.
// A file that doesn't parse (a quote left open) shows as text instead.
import { computed } from "vue";
import { parseTable } from "@/lib/csv";
import { plural } from "@/lib/format";

const MAX = 1000;
const props = defineProps<{ text: string; separator: string }>();
const table = computed(() => parseTable(props.text, props.separator, MAX + 1));
const head = computed(() => table.value.rows[0] ?? []);
const body = computed(() => table.value.rows.slice(1, MAX + 1));
const cut = computed(() => table.value.more || table.value.rows.length > MAX + 1);
</script>

<template>
  <pre v-if="table.unclosed" class="text">{{ text }}</pre>
  <div v-else class="wrap">
    <table class="csv">
      <thead>
        <tr>
          <th class="n" scope="col"><span class="sr-only">Row</span></th>
          <th v-for="(h, i) in head" :key="i" scope="col">{{ h }}</th>
          <th v-for="i in table.width - head.length" :key="'pad' + i" scope="col" />
        </tr>
      </thead>
      <tbody>
        <tr v-for="(r, n) in body" :key="n">
          <th class="n" scope="row">{{ n + 1 }}</th>
          <td v-for="(c, i) in r" :key="i">{{ c }}</td>
          <td v-for="i in table.width - r.length" :key="'pad' + i" />
        </tr>
      </tbody>
    </table>
    <p v-if="cut" class="box-empty small">Only the first {{ plural(MAX, "row") }} are shown; the code view has the rest.</p>
  </div>
</template>

<style scoped>
.wrap {
  overflow-x: auto;
}

.csv {
  border-collapse: collapse;
  font-size: var(--font-size-ui-sm);
}

.csv th,
.csv td {
  padding: var(--space-1) var(--space-3);
  border: var(--border-width) solid var(--color-border-subtle);
  text-align: left;
  vertical-align: top;
  white-space: pre-wrap;
  max-width: 40em;
  overflow-wrap: anywhere;
}

.csv thead th {
  background: var(--color-surface-box-header);
  font-weight: var(--font-weight-semibold);
}

.csv .n {
  color: var(--color-text-secondary);
  font-weight: normal;
  text-align: right;
  font-variant-numeric: tabular-nums;
}

.text {
  margin: 0;
  padding: var(--space-4);
  white-space: pre-wrap;
}
</style>
