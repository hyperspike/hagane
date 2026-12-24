<script setup lang="ts">
// Check annotations at a line of a diff: each with its level, its run (a
// link to the run's page), its lines and its message, as plain text.
import Icon from "@/components/Icon.vue";
import type { LineAnnotation } from "@/lib/annotations";
import { levelClass, levelIcon, levelWords } from "@/lib/checks";
import type { RepoRef } from "@/lib/links";

defineProps<{ repo: RepoRef; items: readonly LineAnnotation[]; showPath?: boolean }>();
const lines = (a: LineAnnotation) => (a.end_line > a.start_line ? `lines ${a.start_line}–${a.end_line}` : `line ${a.start_line}`);
</script>

<template>
  <ul class="line-annotations">
    <li v-for="a in items" :key="a.id" class="ann" :class="`level-${a.annotation_level}`">
      <Icon :name="levelIcon[a.annotation_level]" :class="levelClass[a.annotation_level]" :label="levelWords[a.annotation_level]" />
      <div class="body">
        <p class="small">
          <RouterLink :to="{ name: 'check-run', params: { owner: repo.owner, repo: repo.repo, id: a.check_run_id } }" class="strong">
            {{ a.check_run_name }}
          </RouterLink>
          <template v-if="a.title"> · {{ a.title }}</template>
          <span class="secondary"> · <template v-if="showPath">{{ a.path }}, </template>{{ lines(a) }}</span>
        </p>
        <pre class="message">{{ a.message }}</pre>
      </div>
    </li>
  </ul>
</template>

<style scoped>
.line-annotations {
  list-style: none;
  margin: 0;
  padding: 0;
}

.ann {
  display: flex;
  gap: var(--space-2);
  align-items: flex-start;
  padding: var(--space-2) var(--space-3);
  border-left: 3px solid var(--color-border-default);
}

.level-failure {
  border-left-color: var(--color-danger-text);
}

.level-warning {
  border-left-color: var(--color-attention-text);
}

.body {
  min-width: 0;
  flex: 1;
}

.body p {
  margin: 0;
}

.message {
  white-space: pre-wrap;
  word-break: break-word;
  margin: var(--space-1) 0 0;
  font-family: var(--font-mono);
  font-size: var(--font-size-sm);
}
</style>
