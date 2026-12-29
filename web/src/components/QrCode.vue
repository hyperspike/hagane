<script setup lang="ts">
// A QR code from the server's modules (a row a string of 1 dark and 0
// light), drawn as one SVG path: no image, so nothing for the page's
// content security policy to refuse.
import { computed } from "vue";
import { qrPath, qrQuiet } from "@/lib/localaccounts";

const props = defineProps<{ rows: string[]; label: string }>();
const size = computed(() => (props.rows[0]?.length ?? 0) + 2 * qrQuiet);
const path = computed(() => qrPath(props.rows));
</script>

<template>
  <svg class="qr" role="img" :aria-label="label" :viewBox="`0 0 ${size} ${size}`" shape-rendering="crispEdges">
    <rect width="100%" height="100%" fill="#fff" />
    <path :d="path" fill="#000" />
  </svg>
</template>

<style scoped>
.qr {
  width: 192px;
  height: 192px;
  border-radius: var(--radius-1, 4px);
}
</style>
