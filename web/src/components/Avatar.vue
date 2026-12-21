<script setup lang="ts">
// Until the API carries avatar URLs, a person or org is drawn as initials on
// a colour picked from the name. Every colour carries white text at 4.5:1 or
// better (checked in web/src/lib/avatar.test.ts).
import { computed } from "vue";
import { avatarColor, initials } from "@/lib/avatar";

const props = withDefaults(defineProps<{ name: string; size?: number; square?: boolean }>(), { size: 24, square: true });
const style = computed(() => ({
  width: `${props.size}px`,
  height: `${props.size}px`,
  fontSize: `${Math.round(props.size * 0.42)}px`,
  background: avatarColor(props.name),
}));
</script>

<template>
  <span class="avatar" :class="{ round: !square }" :style="style" aria-hidden="true">{{ initials(name) }}</span>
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

.round {
  border-radius: var(--radius-round);
}
</style>
