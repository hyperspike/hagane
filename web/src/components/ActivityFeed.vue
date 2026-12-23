<script setup lang="ts">
// An activity feed (docs/design/activity.md): an org's, a user's or a
// repo's items, newest first, with category chips, Load more, and a "new
// activity" pill from a cheap poll every minute and when the tab comes
// back into view. load fetches one page; source names the feed, so a
// change reloads it.
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from "vue";
import type { ActivityItem, ActivityPage } from "@/api/types";
import { CATEGORIES, detail, group, icon, isLeaving, memberPlace, pushCommits, pushRange, refName, verb, type Category, type FeedLine } from "@/lib/activity";
import { commitLink, compareLink, issueLink, orgTeamLink, ownerLink, pullLink, releaseLink, repoLink, treeLink, type RepoRef } from "@/lib/links";
import { usePaged } from "@/lib/paged";
import { shortSha } from "@/lib/format";
import Avatar from "./Avatar.vue";
import ErrorState from "./ErrorState.vue";
import Icon from "./Icon.vue";
import LoadMore from "./LoadMore.vue";
import Loading from "./Loading.vue";
import RelTime from "./RelTime.vue";

export interface FeedQuery {
  before?: string;
  limit?: number;
  types?: string;
}

const props = withDefaults(
  defineProps<{
    source: string;
    load: (q: FeedQuery) => Promise<ActivityPage>;
    // Whether each line names its repo: not on a repo's own feed.
    showRepo?: boolean;
    empty: string;
    label?: string;
  }>(),
  { showRepo: true, label: "Activity" },
);

const chosen = reactive(new Set<Category>());
const types = computed(() => [...chosen].sort().join(""));
function toggle(c: Category) {
  if (chosen.has(c)) chosen.delete(c);
  else chosen.add(c);
}
const query = (extra: FeedQuery = {}): FeedQuery => ({ ...(chosen.size ? { types: [...chosen].join(",") } : {}), ...extra });

// Bumped to reload from the top (the pill, or a refocus).
const reloads = ref(0);
const feed = usePaged<ActivityItem>(
  () => [props.source, types.value, reloads.value],
  (cursor) =>
    props.load(query({ limit: 30, ...(cursor ? { before: cursor } : {}) })).then((p) => ({ items: p.items, next_cursor: p.next_before ?? null })),
);
const lines = computed(() => group(feed.items));

// Whether something newer than the top item has happened: one item asked
// for, compared by id.
const fresh = ref(false);
async function check() {
  if (feed.loading || document.visibilityState !== "visible") return;
  const asked = `${props.source}|${types.value}`;
  try {
    const p = await props.load(query({ limit: 1 }));
    // The filters (or the feed) changed while it was asked: its answer is stale.
    if (asked !== `${props.source}|${types.value}`) return;
    const top = p.items[0];
    if (!top || top.id === feed.items[0]?.id) return;
    // Nothing loaded past the first page yet: just show it.
    if (feed.items.length <= 30 && window.scrollY < 200) reload();
    else fresh.value = true;
  } catch {
    // A failed poll changes nothing; the next one tries again.
  }
}
function reload() {
  fresh.value = false;
  reloads.value++;
}
watch(
  () => [props.source, types.value],
  () => (fresh.value = false),
);
let timer: ReturnType<typeof setInterval> | undefined;
const onVisible = () => {
  if (document.visibilityState === "visible") void check();
};
onMounted(() => {
  timer = setInterval(() => void check(), 60_000);
  document.addEventListener("visibilitychange", onVisible);
});
onBeforeUnmount(() => {
  clearInterval(timer);
  document.removeEventListener("visibilitychange", onVisible);
});

const repoOf = (it: ActivityItem): RepoRef => {
  const [owner = "", repo = ""] = (it.repository?.full_name ?? "").split("/");
  return { owner, repo };
};
const lineKey = (l: FeedLine) => l.item.id;
const commentHash = (it: ActivityItem) => (it.subject.comment?.id ? `#comment-${it.subject.comment.id}` : "");
</script>

<template>
  <section class="stack activity" :aria-label="label">
    <div class="chips" role="group" aria-label="Show only">
      <button
        v-for="c in CATEGORIES"
        :key="c.key"
        type="button"
        class="btn btn-small"
        :aria-pressed="chosen.has(c.key)"
        @click="toggle(c.key)"
      >
        {{ c.label }}
      </button>
      <button v-if="chosen.size" type="button" class="btn btn-small" @click="chosen.clear()"><Icon name="x" />Show everything</button>
    </div>
    <button v-if="fresh" type="button" class="btn btn-small pill" @click="reload"><Icon name="sync" />New activity</button>
    <ErrorState v-if="feed.error" :error="feed.error" />
    <Loading v-else-if="feed.loading" />
    <p v-else-if="lines.length === 0 && !feed.next" class="box box-empty">{{ chosen.size ? "Nothing of these kinds yet." : empty }}</p>
    <ul v-else class="box list">
      <li v-for="l in lines" :key="lineKey(l)" class="item">
        <Icon :name="icon(l.item)" class="kind secondary" />
        <div class="body">
          <p class="line">
            <Avatar :name="l.item.actor.login" :src="l.item.actor.avatar_url" :size="20" :square="l.item.actor.kind !== 'user'" />
            <RouterLink :to="ownerLink(l.item.actor.login)" class="strong link-plain">{{ l.item.actor.login }}</RouterLink>
            <span v-if="l.item.actor.on_behalf_of" class="muted">
              for <RouterLink :to="ownerLink(l.item.actor.on_behalf_of)" class="link-plain">{{ l.item.actor.on_behalf_of }}</RouterLink>
            </span>
            <template v-if="l.item.subject.kind === 'push'">
              <span>{{ l.more.length ? `pushed ${l.more.length + 1} times to` : verb(l.item) }}</span>
              <RouterLink
                v-if="l.item.type !== 'push.deleted' && l.item.subject.ref_kind !== 'tag'"
                :to="treeLink(repoOf(l.item), refName(l.item.subject.ref))"
                class="mono"
                >{{ refName(l.item.subject.ref) }}</RouterLink
              >
              <span v-else class="mono">{{ refName(l.item.subject.ref) }}</span>
            </template>
            <template v-else-if="l.item.subject.kind === 'issue' || l.item.subject.kind === 'pull'">
              <span>{{ verb(l.item) }}</span>
              <RouterLink
                :to="l.item.subject.kind === 'pull' ? pullLink(repoOf(l.item), l.item.subject.number!) : issueLink(repoOf(l.item), l.item.subject.number!)"
                class="target"
                >{{ l.item.subject.title }} <span class="muted">#{{ l.item.subject.number }}</span></RouterLink
              >
            </template>
            <template v-else-if="l.item.subject.kind === 'comment' && l.item.subject.issue">
              <span>{{ verb(l.item) }}</span>
              <RouterLink
                :to="
                  l.item.subject.issue.is_pull
                    ? pullLink(repoOf(l.item), l.item.subject.issue.number, '', commentHash(l.item))
                    : issueLink(repoOf(l.item), l.item.subject.issue.number, commentHash(l.item))
                "
                class="target"
                >{{ l.item.subject.issue.title }} <span class="muted">#{{ l.item.subject.issue.number }}</span></RouterLink
              >
            </template>
            <template v-else-if="l.item.subject.kind === 'review' && l.item.subject.pull">
              <span>{{ verb(l.item) }}</span>
              <RouterLink :to="pullLink(repoOf(l.item), l.item.subject.pull.number)" class="target"
                >{{ l.item.subject.pull.title }} <span class="muted">#{{ l.item.subject.pull.number }}</span></RouterLink
              >
            </template>
            <template v-else-if="l.item.subject.kind === 'release' && l.item.subject.release">
              <span>{{ verb(l.item) }}</span>
              <RouterLink :to="releaseLink(repoOf(l.item), l.item.subject.release.tag)" class="target">{{ l.item.subject.release.title || l.item.subject.release.tag }}</RouterLink>
              <span v-if="l.item.subject.release.title && l.item.subject.release.title !== l.item.subject.release.tag" class="muted mono small">{{ l.item.subject.release.tag }}</span>
            </template>
            <template v-else-if="l.item.subject.kind === 'repo' && l.item.repository">
              <span>{{ verb(l.item) }}</span>
              <RouterLink :to="repoLink(repoOf(l.item))" class="target">{{ l.item.repository.full_name }}</RouterLink>
              <Icon v-if="l.item.repository.visibility === 'private'" name="lock" class="lock" aria-label="Private" />
              <span v-if="detail(l.item)">{{ detail(l.item) }}</span>
            </template>
            <template v-else-if="l.item.subject.kind === 'member' && l.item.subject.member">
              <span>{{ verb(l.item) }}</span>
              <RouterLink v-if="!isLeaving(l.item)" :to="ownerLink(l.item.subject.member.login)" class="target">{{ l.item.subject.member.login }}</RouterLink>
              <template v-if="l.item.subject.team && l.item.org">
                <span>{{ memberPlace(l.item) }} team</span>
                <RouterLink :to="orgTeamLink(l.item.org.login, l.item.subject.team.slug)">{{ l.item.subject.team.name }}</RouterLink>
                <span class="muted"
                  >in <RouterLink :to="ownerLink(l.item.org.login)" class="link-plain">{{ l.item.org.login }}</RouterLink></span
                >
              </template>
              <template v-else-if="l.item.repository">
                <template v-if="showRepo">
                  <span v-if="memberPlace(l.item)">{{ memberPlace(l.item) }}</span>
                  <RouterLink :to="repoLink(repoOf(l.item))">{{ l.item.repository.full_name }}</RouterLink>
                  <Icon v-if="l.item.repository.visibility === 'private'" name="lock" class="lock" aria-label="Private" />
                </template>
                <span v-else-if="isLeaving(l.item)">the repository</span>
              </template>
              <template v-else-if="l.item.org">
                <span v-if="memberPlace(l.item)">{{ memberPlace(l.item) }}</span>
                <RouterLink :to="ownerLink(l.item.org.login)">{{ l.item.org.login }}</RouterLink>
              </template>
              <span v-if="detail(l.item)">{{ detail(l.item) }}</span>
            </template>
            <span v-else>{{ verb(l.item) }}</span>
            <span v-if="showRepo && l.item.repository && l.item.subject.kind !== 'repo' && l.item.subject.kind !== 'member'" class="muted">
              in <RouterLink :to="repoLink(repoOf(l.item))" class="link-plain">{{ l.item.repository.full_name }}</RouterLink>
              <Icon v-if="l.item.repository.visibility === 'private'" name="lock" class="lock" aria-label="Private" />
            </span>
            <span class="muted small when"><RelTime :at="l.item.at" /></span>
          </p>
          <p v-if="l.item.subject.comment?.excerpt" class="excerpt secondary">{{ l.item.subject.comment.excerpt }}</p>
          <p v-else-if="l.item.subject.review?.excerpt" class="excerpt secondary">{{ l.item.subject.review.excerpt }}</p>
          <template v-if="l.item.subject.kind === 'push' && l.item.type !== 'push.deleted'">
            <ul v-if="pushCommits(l).commits.length" class="commits small">
              <li v-for="c in pushCommits(l).commits" :key="c.sha">
                <RouterLink :to="commitLink(repoOf(l.item), c.sha)" class="mono">{{ shortSha(c.sha) }}</RouterLink>
                <span class="secondary">{{ c.message }}</span>
              </li>
            </ul>
            <p v-if="pushRange(l).before && pushRange(l).after" class="small">
              <RouterLink :to="compareLink(repoOf(l.item), pushRange(l).before, pushRange(l).after)">
                {{ pushCommits(l).more ? `and ${pushCommits(l).more} more` : "Compare the changes" }}
              </RouterLink>
            </p>
          </template>
        </div>
      </li>
      <li v-if="feed.next" class="more"><LoadMore :loading="feed.loadingMore" @more="feed.more" /></li>
    </ul>
  </section>
</template>

<style scoped>
.chips {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

.btn[aria-pressed="true"] {
  border-color: var(--color-accent-border);
  background: var(--color-surface-box-header);
  font-weight: var(--font-weight-semibold);
}

.pill {
  align-self: center;
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
  background: var(--color-surface-page);
}

.item {
  display: flex;
  gap: var(--space-3);
  padding: var(--space-3) var(--space-4);
  border-top: var(--border-width) solid var(--color-border-default);
}

.item:first-child {
  border-top: 0;
}

.more {
  list-style: none;
}

.kind {
  flex: none;
  margin-top: 3px;
}

.body {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
  min-width: 0;
  flex: 1;
}

.line {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0 var(--space-1);
  margin: 0;
  overflow-wrap: anywhere;
}

.target {
  font-weight: var(--font-weight-semibold);
}

.when {
  margin-left: auto;
  padding-left: var(--space-2);
}

.lock {
  margin-left: 2px;
  vertical-align: text-bottom;
}

.excerpt {
  margin: 0;
  overflow-wrap: anywhere;
}

.commits {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.commits li {
  display: flex;
  gap: var(--space-2);
  min-width: 0;
}

.commits .secondary {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

p.small {
  margin: 0;
}
</style>
