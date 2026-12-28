<script setup lang="ts">
// Org settings › Approval rules: rules the org's repositories inherit.
import ApprovalRuleList from "@/components/approval-rules/ApprovalRuleList.vue";
import { useOrg } from "@/lib/org";

const { login, can } = useOrg();
</script>

<template>
  <ApprovalRuleList :owner="login" :can-write="can('org.rulesets.write')" />
</template>
