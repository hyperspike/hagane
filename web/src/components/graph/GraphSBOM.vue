<script setup lang="ts">
// Downloading the branch's dependencies as a software bill of materials
// (getGraphSBOM): plain links, as the server sends an attachment.
import { computed } from "vue";
import Icon from "@/components/Icon.vue";
import type { RepoRef } from "@/lib/links";

const props = defineProps<{ repo: RepoRef; gitRef: string }>();
const href = (format: "cyclonedx" | "spdx") => {
  const q = new URLSearchParams({ format });
  if (props.gitRef) q.set("ref", props.gitRef);
  return `/api/ui/repos/${encodeURIComponent(props.repo.owner)}/${encodeURIComponent(props.repo.repo)}/graph/sbom?${q}`;
};
const links = computed(() => ({ cyclonedx: href("cyclonedx"), spdx: href("spdx") }));
</script>

<template>
  <section class="box" aria-labelledby="sbom-h">
    <header class="box-header"><h2 id="sbom-h" class="h">Software bill of materials</h2></header>
    <div class="pad row">
      <p class="small grow">
        The dependencies this branch's manifests and lockfiles declare (Go, Cargo, npm, PyPI, Maven and NuGet), with package URLs and checksums.
        Licences aren't included yet.
      </p>
      <a :href="links.cyclonedx" class="btn btn-small" download><Icon name="download" />CycloneDX</a>
      <a :href="links.spdx" class="btn btn-small" download><Icon name="download" />SPDX</a>
    </div>
  </section>
</template>

<style scoped>
.row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

.row p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 16rem;
}

.h {
  margin: 0;
  font-size: var(--font-size-base);
}
</style>
