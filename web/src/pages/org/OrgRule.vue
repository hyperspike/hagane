<script setup lang="ts">
// Org settings › Rulesets › one ruleset (or a new one).
import { computed } from "vue";
import { useRoute } from "vue-router";
import RulesetEditor from "@/components/rulesets/RulesetEditor.vue";
import { param } from "@/lib/links";
import { useOrg } from "@/lib/org";
import { orgRulesets } from "@/lib/rulesetScope";

const route = useRoute();
const { login, can } = useOrg();
const scope = computed(() => orgRulesets(login.value));
const id = computed(() => (route.name === "org-rule" ? param(route.params.id) : ""));
</script>

<template>
  <RulesetEditor :key="id" :scope="scope" :scope-key="login" :id="id" :can-write="can('org.rulesets.write')" />
</template>
