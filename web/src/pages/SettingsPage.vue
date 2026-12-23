<script setup lang="ts">
// Settings › General: the repo itself, its custom properties, its
// collaborators, its code graph, and the danger
// zone (archive, transfer, delete), each as the viewer may change them.
import RepoCollaborators from "@/components/settings/RepoCollaborators.vue";
import RepoDanger from "@/components/settings/RepoDanger.vue";
import RepoGeneral from "@/components/settings/RepoGeneral.vue";
import RepoGraphSettings from "@/components/settings/RepoGraphSettings.vue";
import RepoProperties from "@/components/settings/RepoProperties.vue";
import { useRepo } from "@/lib/repo";

const { repo } = useRepo();
const can = (p: string) => !!repo.data?.viewer_permissions?.includes(p);
</script>

<template>
  <div class="stack">
    <RepoGeneral v-if="can('repo.settings.write')" />
    <RepoProperties v-if="can('repo.properties.read')" :can-write="can('repo.properties.write')" />
    <RepoCollaborators v-if="can('repo.collaborators.read')" :can-write="can('repo.collaborators.write')" />
    <RepoGraphSettings v-if="can('repo.graph.settings.write')" />
    <RepoDanger v-if="can('repo.settings.write') || can('repo.transfer') || can('repo.delete')" :can-archive="can('repo.settings.write')" :can-transfer="can('repo.transfer')" :can-delete="can('repo.delete')" />
  </div>
</template>
