<script setup lang="ts">
// Numbered lines; a line number is a link to #L<n>, and that line is
// highlighted. Highlighting of syntax waits for server-side tokens.
import { computed } from "vue";
import { useRoute } from "vue-router";

const props = defineProps<{ lines: string[] }>();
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
          <td class="code-line">{{ line }}</td>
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
