<script setup lang="ts">
// Settings › Rulesets › one ruleset (or a new one), for a repo.
import { computed } from "vue";
import { useRoute } from "vue-router";
import RulesetEditor from "@/components/rulesets/RulesetEditor.vue";
import { param } from "@/lib/links";
import { useRepo } from "@/lib/repo";
import { repoRulesets } from "@/lib/rulesetScope";

const route = useRoute();
const { ref: repoRef, repo } = useRepo();
const scope = computed(() => repoRulesets(repoRef.value));
const id = computed(() => (route.name === "settings-rule" ? param(route.params.id) : ""));
const canWrite = computed(() => !repo.data?.archived && !!repo.data?.viewer_permissions?.includes("repo.rulesets.write"));
</script>

<template>
  <RulesetEditor :key="id" :scope="scope" :scope-key="`${repoRef.owner}/${repoRef.repo}`" :id="id" :can-write="canWrite" />
</template>
