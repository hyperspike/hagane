<script setup lang="ts">
// One release: its name and state, who published what and when, its notes,
// and its files to download.
import { computed } from "vue";
import type { Release } from "@/api/types";
import Avatar from "@/components/Avatar.vue";
import Icon from "@/components/Icon.vue";
import RelTime from "@/components/RelTime.vue";
import SafeHtml from "@/components/SafeHtml.vue";
import { bytes, shortSha } from "@/lib/format";
import { archiveURL, commitLink, ownerLink, releaseLink, treeLink, type RepoRef } from "@/lib/links";
import { assetURL } from "@/lib/release";

const props = defineProps<{ repo: RepoRef; release: Release; heading: "h1" | "h2" }>();
const r = computed(() => props.release);
const archives = ["zip", "tar.gz"] as const;
</script>

<template>
  <article class="box release" :aria-label="r.title || r.tag">
    <header class="head">
      <div class="title">
        <component :is="heading" class="h">
          <RouterLink v-if="heading === 'h2'" :to="releaseLink(repo, r.tag)" class="link-plain">{{ r.title || r.tag }}</RouterLink>
          <template v-else>{{ r.title || r.tag }}</template>
        </component>
        <span v-if="r.draft" class="tag tag-outline text-attention">Draft</span>
        <span v-if="r.prerelease" class="tag tag-outline">Prerelease</span>
        <span v-if="r.latest" class="tag">Latest</span>
        <span class="spacer" />
        <slot />
      </div>
      <p class="meta small secondary">
        <Avatar :name="r.author.login" :src="r.author.avatar_url" :size="20" :square="r.author.kind !== 'user'" />
        <RouterLink :to="ownerLink(r.author.login)" class="strong link-plain">{{ r.author.login }}</RouterLink>
        <span v-if="r.draft">drafted this <RelTime :at="r.created_at" /></span>
        <span v-else-if="r.published_at">released this <RelTime :at="r.published_at" /></span>
        <span class="at"><Icon name="tag" /><RouterLink v-if="!r.draft" :to="treeLink(repo, r.tag)" class="mono">{{ r.tag }}</RouterLink><span v-else class="mono">{{ r.tag }}</span></span>
        <span v-if="r.commit_id" class="at"><Icon name="git-commit" /><RouterLink :to="commitLink(repo, r.commit_id)" class="mono">{{ shortSha(r.commit_id) }}</RouterLink></span>
      </p>
    </header>
    <SafeHtml v-if="r.body_html" :html="r.body_html" class="notes" />
    <p v-else class="notes secondary">No notes.</p>
    <section v-if="r.assets.length || !r.draft" class="files" aria-label="Downloads">
      <component :is="heading === 'h1' ? 'h2' : 'h3'" class="files-h small">Downloads</component>
      <ul>
        <li v-for="a in r.assets" :key="a.id">
          <Icon name="package" class="secondary" />
          <a :href="assetURL(repo, r.tag, a.name)" download class="name">{{ a.name }}</a>
          <span class="spacer" />
          <span class="mono small muted sum hide-mobile" :title="`SHA-256: ${a.sha256}`">sha256:{{ a.sha256.slice(0, 12) }}…</span>
          <span v-if="a.download_count" class="small muted" :title="`Downloaded ${a.download_count} times`">{{ a.download_count }} ↓</span>
          <span class="small secondary size">{{ bytes(a.size) }}</span>
        </li>
        <template v-if="!r.draft">
          <li v-for="f in archives" :key="f">
            <Icon name="file-zip" class="secondary" />
            <a :href="archiveURL(repo, `refs/tags/${r.tag}`, f)" download class="name">Source code ({{ f }})</a>
          </li>
          <li v-if="r.source_downloads" class="small muted">Source downloaded {{ r.source_downloads }} {{ r.source_downloads === 1 ? "time" : "times" }}</li>
        </template>
      </ul>
    </section>
  </article>
</template>

<style scoped>
.release {
  background: var(--color-surface-page);
}

.head {
  padding: var(--space-4);
  border-bottom: var(--border-width) solid var(--color-border-default);
}

.title {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

.h {
  margin: 0;
  font-size: var(--font-size-h2);
  overflow-wrap: anywhere;
}

.meta {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-1);
  margin: var(--space-2) 0 0;
}

.at {
  display: inline-flex;
  align-items: center;
  gap: var(--space-1);
  margin-left: var(--space-3);
  overflow-wrap: anywhere;
}

.notes {
  margin: 0;
  padding: var(--space-4);
  overflow-wrap: anywhere;
}

.files {
  padding: var(--space-3) var(--space-4);
  border-top: var(--border-width) solid var(--color-border-default);
}

.files-h {
  margin: 0 0 var(--space-1);
}

.files ul {
  margin: 0;
  padding: 0;
  list-style: none;
}

.files li {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  padding: 6px 0;
}

.name {
  overflow-wrap: anywhere;
}

.size {
  min-width: 70px;
  text-align: right;
}
</style>
