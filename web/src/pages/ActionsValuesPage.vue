<script setup lang="ts">
// Repo settings › Secrets and variables.
import { computed } from "vue";
import ValuesPanel from "@/components/actions/ValuesPanel.vue";
import { repoValues } from "@/lib/actionsValues";
import { useRepo } from "@/lib/repo";

const { ref: r } = useRepo();
const scope = computed(() => repoValues(r.value.owner, r.value.repo));
</script>

<template>
  <ValuesPanel :scope="scope" :scope-key="`${r.owner}/${r.repo}`" />
</template>
