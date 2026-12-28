<script setup lang="ts">
// Settings › Approval rules: the repository's, and those it inherits from
// its org (components/approval-rules/ApprovalRuleList.vue).
import { computed } from "vue";
import ApprovalRuleList from "@/components/approval-rules/ApprovalRuleList.vue";
import { useRepo } from "@/lib/repo";

const { ref: repoRef, repo } = useRepo();
const canWrite = computed(() => !!repo.data?.viewer_permissions?.includes("repo.rulesets.write"));
</script>

<template>
  <ApprovalRuleList :owner="repoRef.owner" :repo="repoRef.repo" :can-write="canWrite" />
</template>
