<script setup lang="ts">
// CI findings as rows: severity, tool and rule, the tool's message (data:
// tools quote the code they flag), where, and the declaration it falls in.
import type { GraphFinding } from "@/api/types";
import Icon from "@/components/Icon.vue";
import { keyName } from "@/lib/graph";
import { blobLink, graphNodeLink, type RepoRef } from "@/lib/links";

defineProps<{ repo: RepoRef; gitRef: string; findings: GraphFinding[]; baseline?: string | undefined; hideNode?: boolean }>();
const ICON = { error: "x-circle-fill", warning: "alert", note: "info" } as const;
</script>

<template>
  <ul class="findings">
    <li v-for="f in findings" :key="f.key" class="box-row finding" :class="{ suppressed: f.suppressed }">
      <Icon :name="ICON[f.severity]" class="sev" :class="f.severity" :label="f.severity" />
      <div class="what">
        <div class="head">
          <span class="rule mono small">{{ f.rule_id }}</span>
          <span class="muted small">{{ f.tool }}</span>
          <span class="tag tag-outline small">{{ f.category }}</span>
          <span v-if="baseline && !f.in_baseline" class="tag new" :title="`Not on ${baseline}`">new</span>
          <span v-if="f.suppressed" class="tag" title="The tool marked it suppressed">suppressed</span>
        </div>
        <p v-if="f.message" class="message small">{{ f.message }}</p>
        <div class="where small">
          <RouterLink :to="blobLink(repo, gitRef, f.path, f.start_line)" class="mono ellipsis">{{ f.path }}<template v-if="f.start_line">:{{ f.start_line }}</template></RouterLink>
          <template v-if="f.node && !hideNode">
            <span class="muted">in</span>
            <RouterLink :to="graphNodeLink(repo, f.node, gitRef)" class="mono ellipsis" :title="f.node">{{ keyName(f.node) }}</RouterLink>
          </template>
        </div>
      </div>
    </li>
  </ul>
</template>

<style scoped>
.findings {
  list-style: none;
  margin: 0;
  padding: 0;
}

.finding {
  display: flex;
  align-items: flex-start;
  gap: var(--space-3);
}

.finding.suppressed {
  opacity: 0.7;
}

.sev {
  flex: none;
  margin-top: 2px;
}

.sev.error {
  color: var(--color-danger-text);
}

.sev.warning {
  color: var(--color-attention-text);
}

.sev.note {
  color: var(--color-text-muted);
}

.what {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
  flex: 1;
}

.head,
.where {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--space-2);
  min-width: 0;
}

.rule {
  font-weight: var(--font-weight-semibold);
}

.message {
  margin: 0;
  overflow-wrap: anywhere;
}

.new {
  background: var(--color-danger-bg);
  color: #fff;
}
</style>
