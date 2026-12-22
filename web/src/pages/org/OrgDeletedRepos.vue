<script setup lang="ts">
// An org's deleted repositories, to restore one.
import DeletedRepos from "@/components/DeletedRepos.vue";
import { useOrg } from "@/lib/org";

const { login } = useOrg();
</script>

<template>
  <div class="stack">
    <header>
      <h2 class="h-section">Deleted repositories</h2>
      <p class="muted small intro">
        A deleted repository can be restored, with its issues, pull requests and settings, until the enterprise's retention period ends; a legal hold keeps
        it longer.
      </p>
    </header>
    <DeletedRepos :owner="{ kind: 'org', login }" />
  </div>
</template>

<style scoped>
.intro {
  margin: var(--space-1) 0 0;
}
</style>
