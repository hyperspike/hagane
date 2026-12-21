<script setup lang="ts">
// Org settings › Rulesets: rules for the org's repositories.
import { computed } from "vue";
import RulesetList from "@/components/rulesets/RulesetList.vue";
import { useOrg } from "@/lib/org";
import { orgRulesets } from "@/lib/rulesetScope";

const { login, can } = useOrg();
const scope = computed(() => orgRulesets(login.value));
</script>

<template>
  <RulesetList :scope="scope" :scope-key="login" :can-write="can('org.rulesets.write')" />
</template>
