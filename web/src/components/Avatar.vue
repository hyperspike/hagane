<script setup lang="ts">
// A person's or org's uploaded picture (src, an avatar_url) or, when there
// is none or it fails to load, initials on a colour picked from the name.
// Every colour carries white text at 4.5:1 or better (web/src/lib/avatar.test.ts).
import { computed, ref, watch } from "vue";
import { avatarColor, initials } from "@/lib/avatar";

const props = withDefaults(defineProps<{ name: string; size?: number; square?: boolean; src?: string | undefined }>(), { size: 24, square: true, src: undefined });
const failed = ref(false);
watch(
  () => props.src,
  () => (failed.value = false),
);
const style = computed(() => ({
  width: `${props.size}px`,
  height: `${props.size}px`,
  fontSize: `${Math.round(props.size * 0.42)}px`,
  background: avatarColor(props.name),
}));
</script>

<template>
  <img v-if="src && !failed" :src="src" alt="" class="avatar picture" :class="{ round: !square }" :width="size" :height="size" aria-hidden="true" @error="failed = true" />
  <span v-else class="avatar" :class="{ round: !square }" :style="style" aria-hidden="true">{{ initials(name) }}</span>
</template>

<style scoped>
.avatar {
  flex: none;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  border-radius: var(--radius-default);
  color: #fff;
  font-weight: var(--font-weight-semibold);
  line-height: 1;
  user-select: none;
}

.picture {
  object-fit: cover;
  background: var(--color-surface-inset);
}

.round {
  border-radius: var(--radius-round);
}
</style>
