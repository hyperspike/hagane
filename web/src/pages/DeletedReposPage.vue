<script setup lang="ts">
// The signed-in user's deleted personal repositories, to restore one.
import DeletedRepos from "@/components/DeletedRepos.vue";
import { ownerLink } from "@/lib/links";
import { session } from "@/lib/session";
</script>

<template>
  <div class="container page stack narrow-page">
    <header>
      <RouterLink v-if="session.user" :to="ownerLink(session.user.login)" class="small">Your profile</RouterLink>
      <h1 class="h">Deleted repositories</h1>
      <p class="muted small intro">
        Your own repositories that were deleted. One can be restored, with its issues, pull requests and settings, until the enterprise's retention period
        ends.
      </p>
    </header>
    <DeletedRepos v-if="session.user" :owner="{ kind: 'user', login: session.user.login }" />
  </div>
</template>

<style scoped>
.h {
  margin: var(--space-1) 0 0;
  font-size: var(--font-size-h);
}

.intro {
  margin: var(--space-1) 0 0;
}

.narrow-page {
  max-width: 880px;
}
</style>
