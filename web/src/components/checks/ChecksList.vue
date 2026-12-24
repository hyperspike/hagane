<script setup lang="ts">
// A commit's checks: each context's latest status, worst first.
import { computed } from "vue";
import type { CommitStatus, StatusState } from "@/api/types";
import Icon from "@/components/Icon.vue";
import RelTime from "@/components/RelTime.vue";
import { safeTarget, stateClass, stateIcon, stateWords } from "@/lib/statuses";

const props = defineProps<{ statuses: CommitStatus[]; repo?: { owner: string; repo: string } }>();
const order: Record<StatusState, number> = { failure: 0, error: 1, pending: 2, success: 3 };
const sorted = computed(() => [...props.statuses].sort((a, b) => order[a.state] - order[b.state] || a.context.localeCompare(b.context)));
</script>

<template>
  <ul class="checks">
    <li v-for="s in sorted" :key="s.context" class="check">
      <Icon :name="stateIcon[s.state]" :class="stateClass[s.state]" :label="stateWords[s.state]" />
      <span class="context strong">{{ s.context }}</span>
      <span class="desc secondary ellipsis" :title="s.description">{{ s.description || stateWords[s.state] }}</span>
      <RelTime :at="s.created_at" class="muted small when" />
      <RouterLink v-if="s.check_run_id && repo" :to="{ name: 'check-run', params: { owner: repo.owner, repo: repo.repo, id: s.check_run_id } }" class="small details">
        Details<span class="sr-only"> of {{ s.context }}</span>
      </RouterLink>
      <a v-else-if="safeTarget(s.target_url)" :href="safeTarget(s.target_url)" class="small details" target="_blank" rel="noopener noreferrer">
        Details<span class="sr-only"> of {{ s.context }} (opens in a new tab)</span>
      </a>
    </li>
  </ul>
</template>

<style scoped>
.checks {
  list-style: none;
  margin: 0;
  padding: 0;
}

.check {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  padding: var(--space-1) 0;
  min-width: 0;
}

.context {
  white-space: nowrap;
}

.desc {
  flex: 1;
  min-width: 0;
}

.when,
.details {
  white-space: nowrap;
}
</style>
