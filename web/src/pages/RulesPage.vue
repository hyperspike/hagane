<script setup lang="ts">
// Settings › Rulesets, for a repo.
import { computed } from "vue";
import RulesetList from "@/components/rulesets/RulesetList.vue";
import { useRepo } from "@/lib/repo";
import { repoRulesets } from "@/lib/rulesetScope";

const { ref: repoRef, repo } = useRepo();
const scope = computed(() => repoRulesets(repoRef.value));
const canWrite = computed(() => !repo.data?.archived && !!repo.data?.viewer_permissions?.includes("repo.rulesets.write"));
</script>

<template>
  <RulesetList :scope="scope" :scope-key="`${repoRef.owner}/${repoRef.repo}`" :can-write="canWrite" />
</template>
