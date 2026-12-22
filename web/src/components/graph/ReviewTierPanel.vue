<script setup lang="ts">
// A pull request's review tier (getPullReviewTier), in full: the tier and
// the floor its paths set, the approvals it needs at that tier and has,
// the reasons highest first with the paths behind each, and what the code
// graph contributed, or why it couldn't.
import { computed } from "vue";
import type { components } from "@/api/schema";
import Icon from "@/components/Icon.vue";
import TierTag from "@/components/graph/TierTag.vue";
import { plural } from "@/lib/format";
import { blobLink, type RepoRef } from "@/lib/links";

type Tier = components["schemas"]["PullReviewTier"];
const props = defineProps<{ repo: RepoRef; tier: Tier; base: string }>();
const t = computed(() => props.tier);
const advisory = computed(() => !t.value.rulesets.length);
const met = computed(() => t.value.approvals >= t.value.required_approvals);
const g = computed(() => t.value.graph);
</script>

<template>
  <section class="box tier-panel" aria-labelledby="rt-h">
    <header class="box-header">
      <h2 id="rt-h" class="h">Review tier</h2>
      <TierTag :tier="t.tier" />
      <span v-if="g.state === 'building'" class="tag tag-outline" title="A graph build is under way: the tier may change">Provisional</span>
      <span class="spacer" />
      <span v-if="!advisory && t.required_approvals" class="small" :class="met ? 'text-success' : 'secondary'">
        <Icon :name="met ? 'check' : 'dot-fill'" :size="12" /> {{ t.approvals }} of {{ plural(t.required_approvals, "approval") }}
      </span>
    </header>
    <div class="body">
      <p v-if="advisory" class="small secondary">
        Advisory: no ruleset on <span class="mono">{{ base }}</span> reviews by tier, so it changes nothing about merging.
      </p>
      <p v-else class="small secondary">
        Set by {{ t.rulesets.join(", ") }}.
        <template v-if="t.tier !== t.floor">Its paths alone make it {{ t.floor }}; the code graph raised it.</template>
        <template v-if="t.required_approvals"> At {{ t.tier }} it needs {{ plural(t.required_approvals, "approval") }} to merge.</template>
        <template v-else> At {{ t.tier }} it needs no extra approvals.</template>
      </p>

      <p v-if="g.state === 'building'" class="note small"><Icon name="sync" :size="12" /> The graph of <span class="mono">{{ g.build_ref }}</span> is being built; the tier may change when it is.</p>
      <p v-else-if="g.state === 'failed'" class="note small">
        <Icon name="alert" :size="12" class="text-danger" /> The graph build of <span class="mono">{{ g.build_ref }}</span> failed, so only paths set the tier.
        <span v-if="g.build_error" class="mono err">{{ g.build_error }}</span>
      </p>
      <p v-else-if="g.state === 'not_built'" class="note small"><Icon name="info" :size="12" /> <span class="mono">{{ base }}</span> has no code graph yet, so only paths set the tier.</p>

      <ul v-if="t.reasons.length" class="reasons">
        <li v-for="(r, i) in t.reasons" :key="i" class="reason">
          <Icon :name="r.source === 'graph' ? 'graph' : 'file'" class="secondary" :label="r.source === 'graph' ? 'From the code graph' : 'From the paths it changes'" />
          <div class="grow">
            <p>
              <TierTag :tier="r.tier" /> {{ r.summary }}
              <span v-if="r.ruleset" class="secondary small">({{ r.ruleset }})</span>
            </p>
            <details v-if="r.paths?.length" class="paths">
              <summary class="small secondary">{{ plural(r.paths_count ?? r.paths.length, "path") }}</summary>
              <ul class="small mono">
                <li v-for="pth in r.paths" :key="pth"><RouterLink :to="blobLink(repo, tier.head_sha, pth)">{{ pth }}</RouterLink></li>
                <li v-if="(r.paths_count ?? 0) > r.paths.length" class="secondary">and {{ (r.paths_count ?? 0) - r.paths.length }} more</li>
              </ul>
            </details>
          </div>
        </li>
      </ul>
      <p v-else class="small secondary">Nothing it changes calls for more than a low tier.</p>

      <p v-if="g.state === 'used'" class="small secondary stats">
        In the graph: {{ plural(g.dependents, "dependent") }} in {{ plural(g.dependent_files, "file") }}, across {{ plural(g.communities, "part") }} of the
        code<template v-if="g.mode === 'files'">, by the files it changes (its head has no graph)</template>.
      </p>
      <div v-if="g.deleted_tests.length" class="small">
        <span class="text-danger"><Icon name="alert" :size="12" /> Deletes {{ plural(g.deleted_tests.length, "test file") }}:</span>
        <span v-for="(d, i) in g.deleted_tests" :key="d" class="mono">{{ i ? ", " : " " }}{{ d }}</span>
      </div>
    </div>
  </section>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.box-header {
  gap: var(--space-2);
}

.body {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  padding: var(--space-3) var(--space-4);
}

.body p {
  margin: 0;
}

.note {
  padding: var(--space-2) var(--space-3);
  border-radius: var(--radius-default);
  background: var(--color-surface-inset);
}

.err {
  display: block;
  margin-top: var(--space-1);
  overflow-wrap: anywhere;
}

.reasons {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.reason {
  display: flex;
  align-items: flex-start;
  gap: var(--space-2);
}

.grow {
  flex: 1;
  min-width: 0;
}

.paths ul {
  list-style: none;
  margin: var(--space-1) 0 0;
  padding: 0 0 0 var(--space-3);
  overflow-wrap: anywhere;
}
</style>
