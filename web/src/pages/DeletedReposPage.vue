<script setup lang="ts">
// The signed-in user's deleted personal repositories, to restore one.
import DeletedRepos from "@/components/DeletedRepos.vue";
import { session } from "@/lib/session";
</script>

<template>
  <div class="stack">
    <header>
      <h2 class="title">Deleted repositories</h2>
      <p class="muted small intro">
        Your own repositories that were deleted. One can be restored, with its issues, pull requests and settings, until the enterprise's retention period
        ends.
      </p>
    </header>
    <DeletedRepos v-if="session.user" :owner="{ kind: 'user', login: session.user.login }" />
  </div>
</template>

<style scoped>
.title {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro {
  margin: var(--space-1) 0 0;
}
</style>
