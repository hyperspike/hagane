<script setup lang="ts">
// The merge box's licence row (getPullLicences): the dependencies the pull
// request brings in whose licence is new to the base, as the licence
// policies decide them. Shown only when there's something to say: a
// change, or a licence_compliance rule waiting on the head's code graph.
// Whether it blocks merging is the merge blockers' to say.
import { computed, ref, watch } from "vue";
import { api } from "@/api/client";
import type { LicenceAction, Pull } from "@/api/types";
import Icon from "@/components/Icon.vue";
import { plural } from "@/lib/format";
import { graphLicencesLink, type RepoRef } from "@/lib/links";
import { call, useLoad } from "@/lib/load";

const props = defineProps<{ pull: Pull; repo: RepoRef }>();
const lic = useLoad(
  () => `${props.repo.owner}/${props.repo.repo}#${props.pull.number}@${props.pull.head.sha}`,
  () =>
    call(api.GET("/repos/{owner}/{repo}/pulls/{number}/licences", { params: { path: { ...props.repo, number: props.pull.number } } })).catch(() => undefined),
);
const l = computed(() => lic.data);
const open = ref<boolean | null>(null);
watch(() => props.pull.head.sha, () => (open.value = null));
const expanded = computed(() => open.value ?? !!l.value?.summary.denied);
const waiting = computed(() => !!l.value && l.value.state !== "checked" && l.value.rulesets.length > 0 && !!l.value.policies?.length);
const show = computed(() => !!l.value && (l.value.changes.length > 0 || waiting.value));
const icon = computed(() => (l.value?.summary.denied ? "x" : l.value?.summary.review || waiting.value ? "alert" : "check"));
const iconClass = computed(() => (l.value?.summary.denied ? "text-danger" : l.value?.summary.review || waiting.value ? "text-attention" : "text-success"));
const headline = computed(() => {
  const x = l.value;
  if (!x) return "";
  if (x.state !== "checked") {
    return {
      no_graph: "Dependency licences can't be checked: a branch has no code graph.",
      building: "Dependency licences are checked once the head's code graph is built.",
      stale: "Dependency licences are checked once the head's code graph catches up with its head.",
      failed: "Dependency licences can't be checked: building the head's code graph failed.",
      checked: "",
    }[x.state];
  }
  const parts = [x.summary.added ? `${plural(x.summary.added, "new dependency", "new dependencies")}` : "", x.summary.changed ? `${plural(x.summary.changed, "changed licence")}` : ""]
    .filter(Boolean)
    .join(" and ");
  const verdict = x.summary.denied ? `${x.summary.denied} denied by the licence policy` : x.summary.review ? `${x.summary.review} for review` : "all allowed";
  return `Brings in ${parts}: ${verdict}.`;
});
const actionClass: Record<LicenceAction, string> = { allow: "text-success", review: "text-attention", deny: "text-danger" };
const actionLabel: Record<LicenceAction, string> = { allow: "allowed", review: "for review", deny: "denied" };
</script>

<template>
  <div v-if="show && l" class="licences">
    <div class="row">
      <Icon :name="icon" :class="iconClass" />
      <p>{{ headline }}<span v-if="l.build_error" class="secondary small"> {{ l.build_error }}</span></p>
      <span class="spacer" />
      <button v-if="l.changes.length" type="button" class="btn btn-small" :aria-expanded="expanded" aria-controls="mb-licences" @click="open = !expanded">
        {{ expanded ? "Hide licences" : "Show licences" }}
      </button>
    </div>
    <ul v-if="l.changes.length" v-show="expanded" id="mb-licences" class="list small">
      <li v-for="c in l.changes" :key="`${c.dependency.dependency}@${c.dependency.version}`">
        <span class="mono">{{ c.dependency.dependency }}<template v-if="c.dependency.version">@{{ c.dependency.version }}</template></span>
        <span class="mono"> {{ c.dependency.licence || "licence not known" }}</span>
        <template v-if="c.change === 'changed'"><span class="secondary"> (was {{ c.previous_licences.map((p) => p || "not known").join(", ") }})</span></template>
        <span :class="actionClass[c.dependency.decision.action]"> {{ actionLabel[c.dependency.decision.action] }}</span>
        <span v-if="c.dependency.decision.action !== 'allow'" class="secondary">: {{ c.dependency.decision.reason }}</span>
      </li>
      <li><RouterLink :to="graphLicencesLink(repo, pull.head.cross_repo ? '' : pull.head.ref)">All of the branch's licences</RouterLink></li>
    </ul>
  </div>
</template>

<style scoped>
.row {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.row p {
  margin: 0;
}

.spacer {
  flex: 1;
}

.list {
  margin: var(--space-2) 0 0;
  padding-left: var(--space-6);
}
</style>
