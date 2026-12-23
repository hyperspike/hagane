<script setup lang="ts">
// A package: its versions, the newest first, and its tags; with
// repo.packages.delete, to delete a tag or all of it.
import { computed, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import LoadMore from "@/components/LoadMore.vue";
import PackageOrigin from "@/components/PackageOrigin.vue";
import { bytes } from "@/lib/format";
import { packagesLink, packageVersionLink } from "@/lib/links";
import { call } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { kindOf, shortDigest } from "@/lib/packages";
import { usePaged } from "@/lib/paged";
import { useRepo } from "@/lib/repo";
import RelTime from "@/components/RelTime.vue";

const route = useRoute();
const router = useRouter();
const { ref: repoRef, repo } = useRepo();
const image = computed(() => (typeof route.query.image === "string" ? route.query.image : ""));
const title = computed(() => [repoRef.value.owner, repoRef.value.repo, image.value].filter(Boolean).join("/"));
const changes = ref(0); // a deletion moves what the next page starts at
const key = () => JSON.stringify([repoRef.value, image.value, changes.value]);
const query = (cursor?: string) => ({ limit: 30, ...(image.value ? { image: image.value } : {}), ...(cursor ? { cursor } : {}) });
const versions = usePaged(key, (cursor) => call(api.GET("/repos/{owner}/{repo}/packages/versions", { params: { path: repoRef.value, query: query(cursor) } })));
const tags = usePaged(key, (cursor) => call(api.GET("/repos/{owner}/{repo}/packages/tags", { params: { path: repoRef.value, query: query(cursor) } })));
const canDelete = computed(() => !repo.data?.archived && !!repo.data?.viewer_permissions?.includes("repo.packages.delete"));

const asking = ref<{ tag?: string } | null>(null);
const busy = ref(false);
const error = ref("");
watch([repoRef, image], () => {
  asking.value = null;
  error.value = "";
});
async function remove() {
  const tag = asking.value?.tag;
  const q = image.value ? { image: image.value } : {};
  busy.value = true;
  error.value = "";
  try {
    if (tag) {
      await done(api.DELETE("/repos/{owner}/{repo}/packages/tags/{tag}", { params: { path: { ...repoRef.value, tag }, query: q } }));
      changes.value++;
      asking.value = null;
    } else {
      await done(api.DELETE("/repos/{owner}/{repo}/packages", { params: { path: repoRef.value, query: q } }));
      await router.push(packagesLink(repoRef.value));
    }
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div class="container page stack">
    <p class="small crumb"><RouterLink :to="packagesLink(repoRef)"><Icon name="arrow-left" /> All packages</RouterLink></p>
    <div class="top">
      <h1 class="h1"><Icon name="package" :size="24" class="secondary" /> {{ title }}</h1>
      <button v-if="canDelete && !versions.error" type="button" class="btn btn-small" @click="asking = {}">Delete package</button>
    </div>
    <div v-if="asking" class="box ask" role="alertdialog" aria-label="Confirm deleting">
      <p v-if="asking.tag">Delete the tag <span class="mono">{{ asking.tag }}</span>? What pulls by it stops working. The version it names stays.</p>
      <p v-else>Delete this package, with all its versions and tags? Whatever runs them can't pull them again.</p>
      <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="remove">Delete {{ asking.tag ? "tag" : "package" }}</button>
      <button type="button" class="btn btn-small" @click="asking = null">Keep it</button>
    </div>
    <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
    <ErrorState v-if="versions.error" :error="versions.error" />
    <Loading v-else-if="versions.loading" />
    <template v-else>
      <section class="box" aria-labelledby="versions-h">
        <h2 id="versions-h" class="box-header h">Versions</h2>
        <ul class="list">
          <li v-for="v in versions.items" :key="v.digest" class="item">
            <div class="row">
              <RouterLink :to="packageVersionLink(repoRef, image, v.digest)" class="mono strong">{{ shortDigest(v.digest) }}</RouterLink>
              <span v-for="t in v.tags.slice(0, 8)" :key="t" class="tag tag-outline mono">{{ t }}</span>
              <span v-if="v.tags.length > 8" class="muted small">and {{ v.tags.length - 8 }} more</span>
              <span class="spacer" />
              <span class="muted small">{{ kindOf(v) }}, {{ bytes(v.size) }}</span>
            </div>
            <PackageOrigin :repo="repoRef" :version="v" class="small secondary" />
          </li>
          <LoadMore v-if="versions.next" :loading="versions.loadingMore" @more="versions.more" />
        </ul>
      </section>
      <section v-if="tags.items.length" class="box" aria-labelledby="tags-h">
        <h2 id="tags-h" class="box-header h">Tags</h2>
        <ul class="list">
          <li v-for="t in tags.items" :key="t.name" class="item row">
            <span class="mono strong">{{ t.name }}</span>
            <span v-if="t.immutable" class="tag tag-outline" title="It can't be moved to another version"><Icon name="lock" :size="12" />Immutable</span>
            <RouterLink :to="packageVersionLink(repoRef, image, t.digest)" class="mono small">{{ shortDigest(t.digest) }}</RouterLink>
            <span class="spacer" />
            <span class="muted small">Set <RelTime :at="t.moved_at" /><template v-if="t.moved_by"> by {{ t.moved_by.login }}</template></span>
            <button v-if="canDelete" type="button" class="btn btn-small" :aria-label="`Delete the tag ${t.name}`" @click="asking = { tag: t.name }"><Icon name="trash" /></button>
          </li>
          <LoadMore v-if="tags.next" :loading="tags.loadingMore" @more="tags.more" />
        </ul>
      </section>
      <ErrorState v-else-if="tags.error" :error="tags.error" />
    </template>
  </div>
</template>

<style scoped>
.crumb {
  margin: 0;
}

.top,
.row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

.top {
  justify-content: space-between;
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

.list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.item {
  padding: var(--space-3) var(--space-4);
}

.item + .item {
  border-top: var(--border-width) solid var(--color-border-default);
}

.spacer {
  flex: 1;
}

.ask {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
  padding: var(--space-3) var(--space-4);
}

.ask p {
  flex: 1;
  margin: 0;
}
</style>
