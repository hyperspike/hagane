<script setup lang="ts">
// A repo's settings, in the sections the viewer may change: general,
// collaborators, and the danger zone (archive, transfer, delete).
import { computed } from "vue";
import ErrorState from "@/components/ErrorState.vue";
import RepoCollaborators from "@/components/settings/RepoCollaborators.vue";
import RepoDanger from "@/components/settings/RepoDanger.vue";
import RepoGeneral from "@/components/settings/RepoGeneral.vue";
import { ApiError } from "@/lib/load";
import { useRepo } from "@/lib/repo";

const { repo } = useRepo();
const can = (p: string) => !!repo.data?.viewer_permissions?.includes(p);
const any = computed(() => ["repo.settings.write", "repo.collaborators.read", "repo.transfer", "repo.delete"].some(can));
const denied = new ApiError(403, { title: "Forbidden", detail: "You can't change this repository's settings." });
</script>

<template>
  <div class="container page stack settings">
    <ErrorState v-if="!any" :error="denied" />
    <template v-else>
      <RepoGeneral v-if="can('repo.settings.write')" />
      <RepoCollaborators v-if="can('repo.collaborators.read')" :can-write="can('repo.collaborators.write')" />
      <RepoDanger :can-archive="can('repo.settings.write')" :can-transfer="can('repo.transfer')" :can-delete="can('repo.delete')" />
    </template>
  </div>
</template>

<style scoped>
.settings > :deep(*) {
  max-width: 960px;
}
</style>
