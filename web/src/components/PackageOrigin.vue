<script setup lang="ts">
// Where a package's version came from, as the server saw it: who pushed it,
// for whom, and from which run and commit.
import type { PackageVersion } from "@/api/types";
import RelTime from "./RelTime.vue";
import { shortSha } from "@/lib/format";
import { commitLink, runLink, type RepoRef } from "@/lib/links";

withDefaults(defineProps<{ repo: RepoRef; version: Pick<PackageVersion, "pushed_by" | "on_behalf_of" | "run" | "created_at">; verb?: string }>(), {
  verb: "Pushed",
});
</script>

<template>
  <p class="origin">
    {{ verb }} <RelTime :at="version.created_at" /> by <strong>{{ version.pushed_by?.login ?? "someone who's gone" }}</strong
    ><template v-if="version.on_behalf_of"> for <strong>{{ version.on_behalf_of.login }}</strong></template
    ><template v-if="version.run">
      in <RouterLink :to="runLink(repo, version.run.number)">run #{{ version.run.number }}</RouterLink> of <span class="mono">{{ version.run.workflow }}</span
      ><template v-if="version.run.commit_id">, at <RouterLink :to="commitLink(repo, version.run.commit_id)" class="mono">{{ shortSha(version.run.commit_id) }}</RouterLink></template></template
    >
  </p>
</template>

<style scoped>
.origin {
  margin: 0;
  overflow-wrap: anywhere;
}
</style>
