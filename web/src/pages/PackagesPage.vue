<script setup lang="ts">
// A repo's packages: the images and other artifacts pushed to it, and how
// to push one.
import { computed } from "vue";
import { api } from "@/api/client";
import CopyLine from "@/components/CopyLine.vue";
import LibraryList from "@/components/LibraryList.vue";
import PackageList from "@/components/PackageList.vue";
import { call } from "@/lib/load";
import { usePaged } from "@/lib/paged";
import { useRepo } from "@/lib/repo";

const { ref: repoRef, repo } = useRepo();
const list = usePaged(
  () => JSON.stringify(repoRef.value),
  (cursor) => call(api.GET("/repos/{owner}/{repo}/packages", { params: { path: repoRef.value, query: { limit: 30, ...(cursor ? { cursor } : {}) } } })),
);
const npm = usePaged(
  () => JSON.stringify(repoRef.value),
  (cursor) =>
    call(api.GET("/repos/{owner}/{repo}/packages/{format}", { params: { path: { ...repoRef.value, format: "npm" }, query: { limit: 30, ...(cursor ? { cursor } : {}) } } })),
);
const pypi = usePaged(
  () => JSON.stringify(repoRef.value),
  (cursor) =>
    call(api.GET("/repos/{owner}/{repo}/packages/{format}", { params: { path: { ...repoRef.value, format: "pypi" }, query: { limit: 30, ...(cursor ? { cursor } : {}) } } })),
);
const pypiIndex = computed(() => `${location.origin}/api/packages/${repoRef.value.owner}/pypi/`);
const registry = computed(() => `${location.origin}/api/packages/${repoRef.value.owner}/npm/`);
const maven = usePaged(
  () => JSON.stringify(repoRef.value),
  (cursor) =>
    call(api.GET("/repos/{owner}/{repo}/packages/{format}", { params: { path: { ...repoRef.value, format: "maven" }, query: { limit: 30, ...(cursor ? { cursor } : {}) } } })),
);
const mavenRepo = computed(() => `${location.origin}/api/packages/${repoRef.value.owner}/maven/`);
const name = computed(() => repo.data?.package_name ?? "");
const canWrite = computed(() => !repo.data?.archived && !!repo.data?.viewer_permissions?.includes("repo.packages.write"));
const canPush = computed(() => !!name.value && canWrite.value);
</script>

<template>
  <div class="container page stack">
    <h1 class="h1">Packages</h1>
    <PackageList :packages="list" empty="No images yet. Container images, Helm charts and other OCI artifacts pushed to this repository are listed here." />
    <h2 class="h2">npm</h2>
    <LibraryList :libraries="npm" :empty="`No npm packages yet. Packages of the @${repoRef.owner.toLowerCase()} scope that name this repository are listed here.`" />
    <h2 class="h2">PyPI</h2>
    <LibraryList :libraries="pypi" empty="No Python packages yet. Projects whose Source URL names this repository are listed here." />
    <h2 class="h2">Maven</h2>
    <LibraryList :libraries="maven" empty="No Maven packages yet. Packages whose POM names this repository in its scm url, or that its workflows deploy, are listed here." />
    <section v-if="canPush" class="box" aria-labelledby="push-h">
      <h2 id="push-h" class="box-header h">Push an image</h2>
      <div class="pad">
        <p class="small secondary">
          Sign in with any username, and an <RouterLink :to="{ name: 'user-tokens' }">API token</RouterLink> that has packages:write as the password. A workflow's own
          token works when its job has <span class="mono">permissions: {packages: write}</span>.
        </p>
        <CopyLine label="Sign in" :text="`docker login ${name.split('/')[0]}`" />
        <CopyLine label="Push" :text="`docker push ${name}:TAG`" />
        <p class="small secondary">For more than one image, add a name: <span class="mono">{{ name }}/NAME:TAG</span>.</p>
      </div>
    </section>
    <section v-if="canWrite" class="box" aria-labelledby="publish-h">
      <h2 id="publish-h" class="box-header h">Publish to npm</h2>
      <div class="pad">
        <p class="small secondary">
          Name the package <span class="mono">@{{ repoRef.owner.toLowerCase() }}/NAME</span>, and set its <span class="mono">repository</span> to this repository: the
          package's permissions and visibility are this repository's. Publish with an <RouterLink :to="{ name: 'user-tokens' }">API token</RouterLink> that has
          packages:write, or from a workflow with <span class="mono">permissions: {packages: write}</span> and <span class="mono">NODE_AUTH_TOKEN</span> set to its token.
        </p>
        <CopyLine label="The scope's registry, in .npmrc" :text="`@${repoRef.owner.toLowerCase()}:registry=${registry}`" />
        <CopyLine label="The token, in .npmrc" :text="`${registry.replace(/^https?:/, '')}:_authToken=\${NODE_AUTH_TOKEN}`" />
        <CopyLine label="Publish" text="npm publish" />
      </div>
    </section>
    <section v-if="canWrite" class="box" aria-labelledby="publish-pypi-h">
      <h2 id="publish-pypi-h" class="box-header h">Upload to PyPI</h2>
      <div class="pad">
        <p class="small secondary">
          Set the project's <span class="mono">[project.urls] Source</span> to this repository: the project's permissions and visibility are this repository's. Upload
          as <span class="mono">__token__</span> with an <RouterLink :to="{ name: 'user-tokens' }">API token</RouterLink> that has packages:write as the password, or
          from a workflow with <span class="mono">permissions: {packages: write}</span> and its token.
        </p>
        <CopyLine label="Upload" :text="`twine upload --repository-url ${pypiIndex} -u __token__ dist/*`" />
        <CopyLine label="Install" :text="`pip install --index-url ${pypiIndex}simple/ NAME`" />
      </div>
    </section>
    <section v-if="canWrite" class="box" aria-labelledby="deploy-h">
      <h2 id="deploy-h" class="box-header h">Deploy with Maven or Gradle</h2>
      <div class="pad">
        <p class="small secondary">
          Any groupId will do. Set the POM's <span class="mono">&lt;scm&gt;&lt;url&gt;</span> to this repository, or deploy from its workflows: the package's
          permissions and visibility are this repository's. Deploy with an <RouterLink :to="{ name: 'user-tokens' }">API token</RouterLink> that has packages:write
          as the password, with any username, or from a workflow with <span class="mono">permissions: {packages: write}</span>.
        </p>
        <CopyLine label="The repository's URL, for distributionManagement or Gradle" :text="mavenRepo" />
        <CopyLine label="Deploy" text="mvn deploy" />
      </div>
    </section>
  </div>
</template>

<style scoped>
.h1 {
  margin: 0;
  font-size: var(--font-size-h2);
}

.h2 {
  margin: 0;
  font-size: var(--font-size-h3);
}

.h {
  margin: 0;
  font-size: var(--font-size-body);
}

.pad {
  display: grid;
  gap: var(--space-2);
  padding: var(--space-3) var(--space-4);
}

.pad p {
  margin: 0;
}
</style>
