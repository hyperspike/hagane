<script setup lang="ts">
// Enterprise settings › Rulesets › one ruleset (or a new one).
import { computed } from "vue";
import { useRoute } from "vue-router";
import RulesetEditor from "@/components/rulesets/RulesetEditor.vue";
import { useEnterprise } from "@/lib/enterprise";
import { param } from "@/lib/links";
import { enterpriseRulesets } from "@/lib/rulesetScope";

const route = useRoute();
const { slug, can } = useEnterprise();
const scope = computed(() => enterpriseRulesets(slug.value));
const id = computed(() => (route.name === "enterprise-rule" ? param(route.params.id) : ""));
</script>

<template>
  <RulesetEditor :key="id" :scope="scope" :scope-key="slug" :id="id" :can-write="can('enterprise.rulesets.write')" />
</template>
