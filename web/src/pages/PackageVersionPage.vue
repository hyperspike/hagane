<script setup lang="ts">
// One version of a package: where it came from, how to pull it, its
// platforms, its signed attestations and what refers to it. With repo.packages.write, to tag it;
// with repo.packages.delete, to delete it.
import { computed, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import AttestationsBox from "@/components/AttestationsBox.vue";
import CopyLine from "@/components/CopyLine.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import PackageOrigin from "@/components/PackageOrigin.vue";
import { bytes } from "@/lib/format";
import { packageLink, packageVersionLink, param } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { callSettled, done, failure } from "@/lib/mutate";
import { checkPackageTag, kindOf, pullCommand, shortDigest } from "@/lib/packages";
import { useRepo } from "@/lib/repo";

const route = useRoute();
const router = useRouter();
const { ref: repoRef, repo } = useRepo();
const image = computed(() => (typeof route.query.image === "string" ? route.query.image : ""));
const digest = computed(() => param(route.params.digest));
const query = computed(() => (image.value ? { image: image.value } : {}));
const version = useLoad(
  () => [repoRef.value, image.value, digest.value],
  () => call(api.GET("/repos/{owner}/{repo}/packages/versions/{digest}", { params: { path: { ...repoRef.value, digest: digest.value }, query: query.value } })),
);
const name = computed(() => (repo.data?.package_name ? [repo.data.package_name, image.value].filter(Boolean).join("/") : ""));
const can = (p: string) => !repo.data?.archived && !!repo.data?.viewer_permissions?.includes(p);
const annotations = computed(() => Object.entries(version.data?.annotations ?? {}).sort(([a], [b]) => (a < b ? -1 : 1)));

const tag = ref("");
const confirming = ref(false);
const busy = ref(false);
const error = ref("");
const status = ref("");
// Links lead from one version to another on this page: what was asked of
// one isn't asked of the next.
watch([repoRef, image, digest], () => {
  tag.value = error.value = status.value = "";
  confirming.value = false;
});
async function act(f: () => Promise<void>) {
  busy.value = true;
  error.value = status.value = "";
  try {
    await f();
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
function setTag() {
  const t = tag.value.trim();
  const why = checkPackageTag(t);
  if (why) {
    error.value = why;
    return;
  }
  return act(async () => {
    const of = digest.value;
    await callSettled(api.PUT("/repos/{owner}/{repo}/packages/tags/{tag}", { params: { path: { ...repoRef.value, tag: t }, query: query.value }, body: { digest: of } }));
    if (digest.value !== of || !version.data) return;
    if (!version.data.tags.includes(t)) version.data = { ...version.data, tags: [t, ...version.data.tags] };
    status.value = `${t} names this version now.`;
    tag.value = "";
  });
}
const remove = () =>
  act(async () => {
    await done(api.DELETE("/repos/{owner}/{repo}/packages/versions/{digest}", { params: { path: { ...repoRef.value, digest: digest.value }, query: query.value } }));
    await router.push(packageLink(repoRef.value, image.value));
  });
</script>

<template>
  <div class="container page stack">
    <p class="small crumb">
      <RouterLink :to="packageLink(repoRef, image)"><Icon name="arrow-left" /> {{ [repoRef.owner, repoRef.repo, image].filter(Boolean).join("/") }}</RouterLink>
    </p>
    <ErrorState v-if="version.error" :error="version.error" />
    <Loading v-else-if="version.data?.digest !== digest" />
    <template v-else>
      <div class="top">
        <h1 class="h1 mono">{{ shortDigest(version.data.digest) }}</h1>
        <span v-for="t in version.data.tags" :key="t" class="tag tag-outline mono">{{ t }}</span>
        <span class="spacer" />
        <button v-if="can('repo.packages.delete')" type="button" class="btn btn-small" @click="confirming = true">Delete</button>
      </div>
      <div v-if="confirming" class="box ask" role="alertdialog" aria-label="Delete the version">
        <p>Delete this version, with its tags, its platforms and what refers to it? Whatever runs it can't pull it again.</p>
        <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="remove">Delete version</button>
        <button type="button" class="btn btn-small" @click="confirming = false">Keep it</button>
      </div>
      <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
      <p v-if="status" class="text-success" role="status">{{ status }}</p>
      <section class="box" aria-labelledby="origin-h">
        <h2 id="origin-h" class="box-header h">Where it came from</h2>
        <div class="pad">
          <PackageOrigin :repo="repoRef" :version="version.data" />
          <p class="small muted">Recorded by the server as it was pushed. It says who and what pushed it, not what's in it.</p>
          <p class="small secondary">{{ kindOf(version.data) }}, {{ bytes(version.data.size) }}. <span class="mono digest">{{ version.data.digest }}</span></p>
          <p v-if="version.data.subject" class="small">
            Refers to <RouterLink :to="packageVersionLink(repoRef, image, version.data.subject)" class="mono">{{ shortDigest(version.data.subject) }}</RouterLink>
          </p>
          <CopyLine v-if="name" label="Pull it" :text="pullCommand(name, version.data)" />
        </div>
      </section>
      <form v-if="can('repo.packages.write')" class="box pad tagging" @submit.prevent="setTag">
        <label for="new-tag" class="strong">Tag this version</label>
        <input id="new-tag" v-model="tag" class="input mono" placeholder="v1.2.0" maxlength="128" autocomplete="off" />
        <button type="submit" class="btn btn-primary btn-small" :disabled="busy">Set tag</button>
        <span class="small muted">A tag that names another version moves here, unless it's immutable.</span>
      </form>
      <section v-if="version.data.platforms.length" class="box" aria-labelledby="platforms-h">
        <h2 id="platforms-h" class="box-header h">Platforms</h2>
        <ul class="list">
          <li v-for="p in version.data.platforms" :key="p.digest" class="item">
            <span>{{ p.platform || "Other, such as an attestation" }}</span>
            <RouterLink :to="packageVersionLink(repoRef, image, p.digest)" class="mono small">{{ shortDigest(p.digest) }}</RouterLink>
          </li>
        </ul>
      </section>
      <AttestationsBox :repo="repoRef" :digest="version.data.digest" :name="name" />
      <section v-if="version.data.referrers.length" class="box" aria-labelledby="referrers-h">
        <h2 id="referrers-h" class="box-header h">Signatures, SBOMs and others that refer to it</h2>
        <ul class="list">
          <li v-for="r in version.data.referrers" :key="r.digest" class="item">
            <span>{{ kindOf({ artifact_type: r.artifact_type, media_type: "" }) }}</span>
            <RouterLink :to="packageVersionLink(repoRef, image, r.digest)" class="mono small">{{ shortDigest(r.digest) }}</RouterLink>
          </li>
        </ul>
      </section>
      <section v-if="annotations.length" class="box" aria-labelledby="annotations-h">
        <h2 id="annotations-h" class="box-header h">What its builder says</h2>
        <p class="pad small muted note">Annotations from the image. Nobody has checked them.</p>
        <dl class="pad annotations small">
          <template v-for="[k, v] in annotations" :key="k">
            <dt class="mono secondary">{{ k }}</dt>
            <dd>{{ v }}</dd>
          </template>
        </dl>
      </section>
    </template>
  </div>
</template>

<style scoped>
.crumb,
.pad p,
.note {
  margin: 0;
}

.top,
.item,
.ask,
.tagging {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

.h1 {
  margin: 0;
  font-size: var(--font-size-h2);
}

.h {
  margin: 0;
  font-size: var(--font-size-body);
}

.spacer {
  flex: 1;
}

.pad,
.ask {
  padding: var(--space-3) var(--space-4);
}

.ask p {
  flex: 1;
  margin: 0;
}

.box > .pad:not(.annotations, .note) {
  display: grid;
  gap: var(--space-2);
}

.digest,
.annotations dd {
  overflow-wrap: anywhere;
}

.list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.item {
  justify-content: space-between;
  padding: var(--space-2) var(--space-4);
}

.item + .item {
  border-top: var(--border-width) solid var(--color-border-default);
}

.annotations {
  margin: 0;
  padding-top: 0;
}

.annotations dd {
  margin: 0 0 var(--space-2);
}
</style>
