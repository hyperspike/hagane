<script setup lang="ts">
// An Octicon from the generated subset (icons.gen.ts), drawn from path data
// so no SVG markup is ever inserted as HTML.
import { computed } from "vue";
import { icons, type IconName } from "@/icons.gen";

const props = withDefaults(defineProps<{ name: IconName; size?: number; label?: string }>(), { size: 16 });
const icon = computed(() => icons[props.name]);
</script>

<template>
  <svg
    class="icon"
    :width="size"
    :height="size"
    :viewBox="`0 0 ${icon.width} 16`"
    fill="currentColor"
    :role="label ? 'img' : undefined"
    :aria-label="label"
    :aria-hidden="label ? undefined : 'true'"
    focusable="false"
  >
    <path v-for="(d, i) in icon.paths" :key="i" :d="d" />
  </svg>
</template>

<style scoped>
.icon {
  flex: none;
  display: inline-block;
  overflow: visible;
}
</style>
