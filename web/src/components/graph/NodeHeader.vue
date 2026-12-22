<script setup lang="ts">
// A symbol page's header: what the node is, where, and what the graph knows
// about it (community, complexity, tests, hotspot), with a warning when
// its callers may be more than the graph shows.
import { computed } from "vue";
import type { GraphNodeDetail } from "@/api/types";
import Icon from "@/components/Icon.vue";
import { communityAnchor, formatCount, hubScore, kindLabel } from "@/lib/graph";
import { plural } from "@/lib/format";
import { blobLink, graphLink, type RepoRef } from "@/lib/links";

const props = defineProps<{ repo: RepoRef; gitRef: string; detail: GraphNodeDetail }>();
const n = computed(() => props.detail.node);
const community = computed(() => (props.detail.community?.label ? props.detail.community : undefined));
</script>

<template>
  <section class="box" aria-labelledby="node-h">
    <div class="box-body head">
      <div class="title-row">
        <span class="tag tag-outline">{{ kindLabel(n.kind) }}</span>
        <h1 id="node-h" class="name">{{ n.name }}</h1>
        <span v-if="n.test?.kind" class="tag" title="A test declaration"><Icon name="check" :size="12" />{{ n.test.framework || n.test.kind }}</span>
        <span v-if="detail.hotspot" class="tag hotspot" title="Complex, in a file that changes often: the riskiest code to change"><Icon name="zap" :size="12" />Hotspot</span>
      </div>
      <p v-if="n.qualified_name && n.qualified_name !== n.name" class="muted mono small qual">{{ n.qualified_name }}</p>
      <pre v-if="n.signature" class="signature"><code>{{ n.signature }}</code></pre>
      <p v-if="n.summary" class="summary">{{ n.summary }}</p>
      <dl class="facts small">
        <div>
          <dt class="muted">Defined in</dt>
          <dd>
            <RouterLink :to="blobLink(repo, gitRef, n.file, n.start_line)" class="mono">{{ n.file }}<template v-if="n.start_line">:{{ n.start_line }}</template></RouterLink>
          </dd>
        </div>
        <div v-if="community">
          <dt class="muted">Community</dt>
          <dd>
            <RouterLink :to="{ ...(graphLink(repo, gitRef) as object), hash: `#${communityAnchor(community.id)}` }">{{ community.label }}</RouterLink>
          </dd>
        </div>
        <div v-if="n.hub_score !== undefined">
          <dt class="muted">Hub score</dt>
          <dd>{{ hubScore(n.hub_score) }}</dd>
        </div>
        <div>
          <dt class="muted">Edges</dt>
          <dd>{{ formatCount(n.degree) }}</dd>
        </div>
        <div v-if="n.complexity">
          <dt class="muted">Complexity</dt>
          <dd>{{ n.complexity }}</dd>
        </div>
      </dl>
    </div>
    <p v-if="n.unlinked_calls" class="box-row warn small" role="note">
      <Icon name="alert" />
      {{ plural(n.unlinked_calls, "call") }} naming {{ n.name }} couldn't be linked to one target, so it may have callers the graph doesn't show.
    </p>
  </section>
</template>

<style scoped>
.head {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.title-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--space-2);
}

.name {
  margin: 0;
  font-size: var(--font-size-lg);
  font-weight: var(--font-weight-semibold);
  overflow-wrap: anywhere;
}

.hotspot {
  color: var(--color-attention-text);
}

.qual,
.summary {
  margin: 0;
  overflow-wrap: anywhere;
}

.signature {
  margin: 0;
  padding: var(--space-2) var(--space-3);
  border-radius: var(--radius-default);
  background: var(--color-surface-inset);
  font-family: var(--font-mono);
  font-size: var(--font-size-code);
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}

.facts {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-2) var(--space-6);
  margin: 0;
}

.facts dd {
  margin: 0;
}

.warn {
  margin: 0;
  color: var(--color-attention-text);
}
</style>
