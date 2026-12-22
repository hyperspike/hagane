<script setup lang="ts">
// Enterprise settings › Rulesets: rules for repositories across every org.
import { computed } from "vue";
import RulesetList from "@/components/rulesets/RulesetList.vue";
import { useEnterprise } from "@/lib/enterprise";
import { enterpriseRulesets } from "@/lib/rulesetScope";

const { slug, can } = useEnterprise();
const scope = computed(() => enterpriseRulesets(slug.value));
</script>

<template>
  <RulesetList :scope="scope" :scope-key="slug" :can-write="can('enterprise.rulesets.write')" />
</template>
