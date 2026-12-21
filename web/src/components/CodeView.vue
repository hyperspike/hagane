<script setup lang="ts">
// Numbered lines; a line number is a link to #L<n>, and that line is
// highlighted. With the server's syntax runs (getBlob highlight), each line
// is spans of text classed tk-<class>: no HTML is inserted.
import { computed } from "vue";
import { useRoute } from "vue-router";

type Run = string[]; // [class, text]
const props = defineProps<{ lines: string[]; tokens?: Run[][] | undefined }>();
// Runs only when they match the lines one for one; else plain text.
const runs = computed(() => (props.tokens && props.tokens.length === props.lines.length ? props.tokens : undefined));
const route = useRoute();
const selected = computed(() => {
  const m = /^#L(\d+)$/.exec(route.hash);
  return m ? Number(m[1]) : 0;
});
const width = computed(() => String(props.lines.length).length);
</script>

<template>
  <div class="code-scroll">
    <table class="code-table">
      <tbody>
        <tr v-for="(line, i) in lines" :id="`L${i + 1}`" :key="i" :class="{ selected: selected === i + 1 }">
          <td class="code-num" :style="{ minWidth: `${width + 4}ch` }">
            <RouterLink :to="{ hash: `#L${i + 1}` }" :aria-label="`Line ${i + 1}`">{{ i + 1 }}</RouterLink>
          </td>
          <td v-if="runs" class="code-line"><span v-for="(r, j) in runs[i]" :key="j" :class="r[0] ? `tk-${r[0]}` : undefined">{{ r[1] }}</span></td>
          <td v-else class="code-line">{{ line }}</td>
        </tr>
      </tbody>
    </table>
  </div>
</template>

<style scoped>
.code-scroll {
  overflow-x: auto;
  padding-block: 6px;
}
</style>
