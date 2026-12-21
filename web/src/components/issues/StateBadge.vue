<script setup lang="ts">
// Open, closed (completed or not planned), merged or draft, as a pill.
import { computed } from "vue";
import Icon from "@/components/Icon.vue";
import type { IconName } from "@/icons.gen";

const props = defineProps<{ state: "open" | "closed"; reason?: string | undefined; pull?: boolean; merged?: boolean; draft?: boolean }>();
const look = computed((): { cls: string; icon: IconName; text: string } => {
  if (props.merged) return { cls: "merged", icon: "git-merge", text: "Merged" };
  if (props.pull) {
    if (props.state === "closed") return { cls: "closed", icon: "git-pull-request-closed", text: "Closed" };
    return props.draft ? { cls: "draft", icon: "git-pull-request", text: "Draft" } : { cls: "open", icon: "git-pull-request", text: "Open" };
  }
  if (props.state === "open") return { cls: "open", icon: "issue-opened", text: "Open" };
  return props.reason === "not_planned" || props.reason === "duplicate"
    ? { cls: "draft", icon: "skip", text: "Closed: not planned" }
    : { cls: "closed", icon: "issue-closed", text: "Closed" };
});
</script>

<template>
  <span class="state" :class="look.cls"><Icon :name="look.icon" />{{ look.text }}</span>
</template>

<style scoped>
.state {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  height: 28px;
  padding: 0 12px;
  border-radius: var(--radius-pill);
  font-weight: var(--font-weight-medium);
  color: var(--color-state-open-text);
}

.open {
  background: var(--color-state-open-bg);
}

.closed {
  background: var(--color-danger-bg);
}

.merged {
  background: var(--color-accent-bg);
  color: var(--color-text-on-accent);
}

.draft {
  background: var(--color-state-neutral-bg);
  color: var(--color-text-strong);
}
</style>
