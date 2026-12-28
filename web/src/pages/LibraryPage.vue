<script setup lang="ts">
// A package of npm's, PyPI's or Maven's: how to install it, its tags, and its
// versions with their provenance. Staged versions (an agent's) wait for a person to
// release them; with repo.packages.delete, a version can be unpublished.
import { computed, ref, watch } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import type { LibraryVersion } from "@/api/types";
import CopyBlock from "@/components/CopyBlock.vue";
import CopyLine from "@/components/CopyLine.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import LoadMore from "@/components/LoadMore.vue";
import PackageOrigin from "@/components/PackageOrigin.vue";
import RelTime from "@/components/RelTime.vue";
import { bytes } from "@/lib/format";
import { packagesLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { usePaged } from "@/lib/paged";
import { useRepo } from "@/lib/repo";

type Format = "npm" | "pypi" | "maven";
const route = useRoute();
const { ref: repoRef, repo } = useRepo();
const format = computed(() => String(route.params.format) as Format);
const name = computed(() => String(route.params.name));
const path = computed(() => ({ ...repoRef.value, format: format.value, name: name.value }));
const changes = ref(0);
const key = () => JSON.stringify([path.value, changes.value]);
const pkg = useLoad(key, () => call(api.GET("/repos/{owner}/{repo}/packages/{format}/{name}", { params: { path: path.value } })));
const versions = usePaged(key, (cursor) =>
  call(api.GET("/repos/{owner}/{repo}/packages/{format}/{name}/versions", { params: { path: path.value, query: { limit: 30, ...(cursor ? { cursor } : {}) } } })),
);
const perms = computed(() => (repo.data?.archived ? [] : (repo.data?.viewer_permissions ?? [])));
const canWrite = computed(() => perms.value.includes("repo.packages.write"));
const canDelete = computed(() => perms.value.includes("repo.packages.delete"));
const npmrc = computed(() => {
  const r = pkg.data?.registry ?? "";
  const scope = pkg.data?.name.split("/")[0] ?? "";
  return { scope: `${scope}:registry=${r}`, auth: `${r.replace(/^https?:/, "")}:_authToken=\${NODE_AUTH_TOKEN}` };
});
// PyPI's: the simple index, and with a token in its address.
const pip = computed(() => {
  const r = pkg.data?.registry ?? "";
  return { index: `${r}simple/`, authed: `${r.replace(/^(https?:\/\/)/, "$1__token__:TOKEN@")}simple/` };
});

/** Maven's snippets: the dependency, Gradle's line, and the repository and its credentials. */
const maven = computed(() => {
  const r = pkg.data?.registry ?? "";
  const [group, artifact] = (pkg.data?.name ?? ":").split(":");
  const version = pkg.data?.latest || "VERSION";
  const id = `hagane-${pkg.data?.owner.toLowerCase() ?? ""}`;
  return {
    dependency: `<dependency>\n  <groupId>${group}</groupId>\n  <artifactId>${artifact}</artifactId>\n  <version>${version}</version>\n</dependency>`,
    gradle: `implementation("${group}:${artifact}:${version}")`,
    repository: `<repository>\n  <id>${id}</id>\n  <url>${r}</url>\n</repository>`,
    server: `<server>\n  <id>${id}</id>\n  <username>token</username>\n  <password>\${env.HAGANE_TOKEN}</password>\n</server>`,
    gradleRepo: `repositories {\n  maven {\n    url = uri("${r}")\n    credentials { username = "token"; password = System.getenv("HAGANE_TOKEN") }\n  }\n}`,
  };
});

const asking = ref<string | null>(null); // the version to unpublish
const busy = ref(false);
const error = ref("");
watch(path, () => {
  asking.value = null;
  error.value = "";
});
async function act(f: () => Promise<unknown>) {
  busy.value = true;
  error.value = "";
  try {
    await f();
    asking.value = null;
    changes.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const release = (v: LibraryVersion) =>
  act(() =>
    done(api.POST("/repos/{owner}/{repo}/packages/{format}/{name}/versions/{version}/release", { params: { path: { ...path.value, version: v.version } }, body: {} })),
  );
const unpublish = (version: string) =>
  act(() => done(api.DELETE("/repos/{owner}/{repo}/packages/{format}/{name}/versions/{version}", { params: { path: { ...path.value, version } } })));
/** A version's provenance, as PackageOrigin shows an image's. */
const origin = (v: LibraryVersion) => ({
  created_at: v.created_at,
  ...(v.published_by ? { pushed_by: v.published_by } : {}),
  ...(v.on_behalf_of ? { on_behalf_of: v.on_behalf_of } : {}),
  ...(v.run ? { run: v.run } : {}),
});
const size = (v: LibraryVersion) => v.files.reduce((n, f) => n + f.size, 0);
</script>

<template>
  <div class="container page stack">
    <p class="small crumb"><RouterLink :to="packagesLink(repoRef)"><Icon name="arrow-left" /> All packages</RouterLink></p>
    <ErrorState v-if="pkg.error" :error="pkg.error" />
    <Loading v-else-if="!pkg.data" />
    <template v-else>
      <div class="top">
        <h1 class="h1"><Icon name="package" :size="24" class="secondary" /> {{ pkg.data.name }}</h1>
        <span v-if="pkg.data.latest" class="tag tag-outline mono">{{ pkg.data.latest }}</span>
      </div>
      <p v-if="pkg.data.description" class="secondary desc">{{ pkg.data.description }}</p>
      <section v-if="format === 'maven'" class="box" aria-labelledby="install-h">
        <h2 id="install-h" class="box-header h">Install</h2>
        <div class="pad">
          <CopyBlock label="The dependency, in pom.xml" :text="maven.dependency" />
          <CopyLine label="Or in Gradle" :text="maven.gradle" />
          <p class="small secondary">
            Add this organization's repository to the POM's <span class="mono">&lt;repositories&gt;</span> (and to
            <span class="mono">&lt;distributionManagement&gt;</span> to deploy):
          </p>
          <CopyBlock label="The repository, in pom.xml" :text="maven.repository" />
          <p class="small secondary">
            For a private repository's packages, or to deploy, give it an <RouterLink :to="{ name: 'user-tokens' }">API token</RouterLink> with packages:read or
            packages:write as the password, with any username, in <span class="mono">~/.m2/settings.xml</span>. In a workflow, use the job's token, with
            <span class="mono">permissions: {packages: write}</span> to deploy.
          </p>
          <CopyBlock label="The server, in settings.xml" :text="maven.server" />
          <CopyBlock label="Or Gradle's repository" :text="maven.gradleRepo" />
        </div>
      </section>
      <section v-else class="box" aria-labelledby="install-h">
        <h2 id="install-h" class="box-header h">Install</h2>
        <div v-if="format === 'pypi'" class="pad">
          <p class="small secondary">Install from this organization's index:</p>
          <CopyLine label="Install" :text="`pip install --index-url ${pip.index} ${pkg.data.name}`" />
          <p class="small secondary">
            For a private repository's packages, sign in as <span class="mono">__token__</span> with an
            <RouterLink :to="{ name: 'user-tokens' }">API token</RouterLink> that has packages:read as the password: in the index's address, or once in
            <span class="mono">pip.conf</span> under <span class="mono">[global]</span>. Use <span class="mono">index-url</span>, not
            <span class="mono">extra-index-url</span>, so a name here is never fetched from elsewhere.
          </p>
          <CopyLine label="In pip.conf" :text="`index-url = ${pip.authed}`" />
          <p class="small secondary">
            To upload, with packages:write, or from a workflow with <span class="mono">permissions: {packages: write}</span> and the job's token as the password:
          </p>
          <CopyLine label="Upload" :text="`twine upload --repository-url ${pkg.data.registry} -u __token__ dist/*`" />
        </div>
        <div v-else class="pad">
          <p class="small secondary">Point npm at this organization's registry for its scope, once, in <span class="mono">.npmrc</span>:</p>
          <CopyLine label="The scope's registry" :text="npmrc.scope" />
          <p class="small secondary">
            For a private repository's packages, or to publish, add an <RouterLink :to="{ name: 'user-tokens' }">API token</RouterLink> with packages:read or
            packages:write. In a workflow, set <span class="mono">NODE_AUTH_TOKEN</span> to the job's token, with
            <span class="mono">permissions: {packages: write}</span> to publish.
          </p>
          <CopyLine label="The token" :text="npmrc.auth" />
          <CopyLine label="Install" :text="pkg.data.install" />
        </div>
      </section>
      <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
      <section class="box" aria-labelledby="versions-h">
        <h2 id="versions-h" class="box-header h">Versions</h2>
        <ErrorState v-if="versions.error" :error="versions.error" />
        <Loading v-else-if="versions.loading" />
        <ul v-else class="list">
          <li v-for="v in versions.items" :key="v.version" class="item">
            <div class="row">
              <span class="mono strong">{{ v.version }}</span>
              <span v-for="t in v.tags" :key="t" class="tag tag-outline mono">{{ t }}</span>
              <span v-if="!v.released" class="tag tag-outline" title="An agent published it: clients don't see it until a person releases it">Staged</span>
              <span v-if="v.deprecated" class="tag tag-outline text-danger" :title="v.deprecated">{{ format === "pypi" ? "Yanked" : "Deprecated" }}</span>
              <span class="spacer" />
              <span class="muted small">{{ bytes(size(v)) }}</span>
              <button v-if="!v.released && canWrite" type="button" class="btn btn-small btn-primary" :disabled="busy" @click="release(v)">
                Release{{ v.staged_tags.length ? ` as ${v.staged_tags.join(", ")}` : "" }}
              </button>
              <button v-if="canDelete" type="button" class="btn btn-small" :aria-label="`Unpublish ${v.version}`" @click="asking = v.version"><Icon name="trash" /></button>
            </div>
            <div v-if="asking === v.version" class="ask" role="alertdialog" aria-label="Confirm unpublishing">
              <p>Unpublish {{ v.version }}? Whatever installs it stops working, and the version can never be published again.</p>
              <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="unpublish(v.version)">Unpublish</button>
              <button type="button" class="btn btn-small" @click="asking = null">Keep it</button>
            </div>
            <p v-if="v.deprecated" class="small text-danger">{{ v.deprecated }}</p>
            <PackageOrigin :repo="repoRef" :version="origin(v)" verb="Published" class="small secondary" />
            <p v-if="Object.keys(v.claims).length" class="small muted claims">
              It says:
              <template v-for="(c, k) in v.claims" :key="k"> <span class="mono">{{ k }}</span> {{ c }};</template>
            </p>
            <p v-for="f in v.files" :key="f.filename" class="small muted mono file">
              <a :href="f.url" download>{{ f.filename }}</a>
              <template v-if="format === 'pypi'"> sha256 {{ f.sha256.slice(0, 16) }}…</template>
              <template v-else-if="format === 'maven'"> sha1 {{ f.sha1 }}</template>
              <template v-else> sha512 {{ f.sha512.slice(0, 16) }}…</template>
            </p>
          </li>
          <li v-if="!versions.items.length" class="item muted">No versions.</li>
          <LoadMore v-if="versions.next" :loading="versions.loadingMore" @more="versions.more" />
        </ul>
      </section>
      <section v-if="pkg.data.tags.length" class="box" aria-labelledby="tags-h">
        <h2 id="tags-h" class="box-header h">Tags</h2>
        <ul class="list">
          <li v-for="t in pkg.data.tags" :key="t.name" class="item row">
            <span class="mono strong">{{ t.name }}</span>
            <span class="mono small">{{ t.version }}</span>
            <span class="spacer" />
            <span class="muted small">Set <RelTime :at="t.moved_at" /><template v-if="t.moved_by"> by {{ t.moved_by.login }}</template></span>
          </li>
        </ul>
      </section>
    </template>
  </div>
</template>

<style scoped>
.crumb,
.desc,
.item p {
  margin: 0;
}

.top,
.row,
.ask {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

.h1 {
  margin: 0;
  font-size: var(--font-size-h2);
  overflow-wrap: anywhere;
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

.list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.item {
  display: grid;
  gap: var(--space-1);
  padding: var(--space-3) var(--space-4);
}

.item + .item {
  border-top: var(--border-width) solid var(--color-border-default);
}

.claims,
.file {
  overflow-wrap: anywhere;
}

.spacer {
  flex: 1;
}

.ask p {
  flex: 1;
}
</style>
