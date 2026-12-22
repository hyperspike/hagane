<script setup lang="ts">
// Search across the forge: issues and pull requests, repositories,
// organizations, and code (by its text, or by what it does). What was
// asked and which tab stay in the URL, so results can be linked to.
import { computed, nextTick, onMounted, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import Avatar from "@/components/Avatar.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import RepoList from "@/components/RepoList.vue";
import type { IconName } from "@/icons.gen";
import { formatCount, keyName } from "@/lib/graph";
import { queryParam } from "@/lib/graphref";
import { blobLink, graphNodeLink, issueLink, ownerLink, pullLink, repoLink, searchLink, type SearchType } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { usePaged } from "@/lib/paged";

type IssueHit = components["schemas"]["IssueSearchHit"];
type CodeMatch = components["schemas"]["CodeSearchMatch"];
type CodeRepos = components["schemas"]["CodeSearchRepos"];

// short: the label on a phone, so all four tabs fit.
const TABS: { type: SearchType; label: string; short: string; icon: IconName }[] = [
  { type: "issues", label: "Issues and pull requests", short: "Issues", icon: "issue-opened" },
  { type: "repositories", label: "Repositories", short: "Repos", icon: "repo" },
  { type: "orgs", label: "Organizations", short: "Orgs", icon: "organization" },
  { type: "code", label: "Code", short: "Code", icon: "code" },
];

// The filters each kind of search takes, for the hint under the box. A
// trailing ":" is one to finish with a name.
const FILTERS: Record<SearchType | "meaning", string[]> = {
  issues: ["is:open", "is:closed", "is:issue", "is:pr", "is:merged", "is:draft", "label:", "author:", "assignee:", "repo:", "org:", "sort:updated"],
  repositories: ["org:", "topic:", "is:public", "is:private", "is:archived", "sort:updated", "sort:name"],
  orgs: ["sort:login"],
  code: ["repo:", "org:", "path:", "branch:", "case:sensitive", "/regex/"],
  meaning: ["repo:", "org:", "branch:", "kind:function", "kind:type"],
};

const route = useRoute();
const router = useRouter();
const q = computed(() => queryParam(route.query.q).trim());
const type = computed<SearchType>(() => {
  const t = queryParam(route.query.type);
  return TABS.some((x) => x.type === t) ? (t as SearchType) : "issues";
});
const meaning = computed(() => type.value === "code" && queryParam(route.query.mode) === "meaning");
const filters = computed(() => FILTERS[meaning.value ? "meaning" : type.value]);

const field = ref(q.value);
watch(q, (v) => (field.value = v));
const input = ref<HTMLInputElement>();
onMounted(() => {
  if (!q.value) input.value?.focus();
});
const go = (to: { q?: string; type?: SearchType; meaning?: boolean }) =>
  router.push(searchLink(to.q ?? q.value, to.type ?? type.value, to.meaning ?? meaning.value));

/** Add a filter to what's typed; one that needs a name waits for it,
 * and a regular expression waits with the caret between its slashes. */
async function addFilter(f: string) {
  const regex = f === "/regex/";
  const text = field.value.trimEnd();
  const before = `${text ? `${text} ` : ""}${regex ? "/" : f}`;
  field.value = `${before}${regex ? "/" : f.endsWith(":") ? "" : " "}`;
  await nextTick();
  input.value?.focus();
  input.value?.setSelectionRange(before.length, before.length);
  if (!f.endsWith(":") && !regex) void go({ q: field.value.trim() });
}

// A search runs only on the tab shown and only with something to find;
// total is the first page's count of every match.
const total = ref<number>();
const active = (t: SearchType) => !!q.value && type.value === t;
const key = () => JSON.stringify([type.value, q.value]);
function paged<T>(t: SearchType, fetch: (query: { q: string; limit: number; cursor?: string }) => Promise<{ items: T[]; total_count: number; next_cursor?: string | null }>) {
  return usePaged<T>(key, async (cursor) => {
    if (!active(t)) return { items: [] };
    const p = await fetch({ q: q.value, limit: 25, ...(cursor ? { cursor } : {}) });
    if (!cursor) total.value = p.total_count;
    return p;
  });
}
watch(key, () => (total.value = undefined));
const issues = paged<IssueHit>("issues", (query) => call(api.GET("/search/issues", { params: { query } })));
const repos = paged("repositories", (query) => call(api.GET("/search/repositories", { params: { query } })));
const orgs = paged("orgs", (query) => call(api.GET("/search/orgs", { params: { query } })));
const code = useLoad(
  () => JSON.stringify([type.value, q.value, meaning.value]),
  async () => {
    if (!active("code")) return undefined;
    const query = { q: q.value, limit: 100 };
    if (meaning.value) return { kind: "meaning" as const, ...(await call(api.GET("/search/code/semantic", { params: { query } }))) };
    return { kind: "text" as const, ...(await call(api.GET("/search/code", { params: { query } }))) };
  },
);

// Text matches come by repo, then file and line: one run per file.
const fileRuns = computed(() => {
  const d = code.data;
  if (d?.kind !== "text") return [];
  const runs: { key: string; repo: { owner: string; repo: string }; ref: string; file: string; matches: CodeMatch[] }[] = [];
  for (const m of d.items) {
    const k = `${m.repository.owner}/${m.repository.name}@${m.ref}:${m.file}`;
    const last = runs[runs.length - 1];
    if (last?.key === k) last.matches.push(m);
    else runs.push({ key: k, repo: { owner: m.repository.owner, repo: m.repository.name }, ref: m.ref, file: m.file, matches: [m] });
  }
  return runs;
});
const codeUnavailable = computed(() => code.error?.status === 503);
const reposNote = (r: CodeRepos) => {
  const parts = [`Searched ${r.searched} ${r.searched === 1 ? "repository" : "repositories"}`];
  if (r.without_graph) parts.push(`${r.without_graph} not yet indexed`);
  if (r.not_searched) parts.push(`${r.not_searched} more not searched: narrow it with repo: or org:`);
  return parts.join(" · ");
};

const hitRepo = (h: IssueHit) => ({ owner: h.repository.owner, repo: h.repository.name });
const hitLink = (h: IssueHit) => (h.pull_request ? pullLink(hitRepo(h), h.number) : issueLink(hitRepo(h), h.number));
function hitIcon(h: IssueHit): { name: IconName; cls: string; label: string } {
  if (h.pull_request) {
    if (h.merged) return { name: "git-merge", cls: "merged", label: "Merged pull request" };
    if (h.state === "closed") return { name: "git-pull-request-closed", cls: "text-danger", label: "Closed pull request" };
    if (h.draft) return { name: "git-pull-request", cls: "muted", label: "Draft pull request" };
    return { name: "git-pull-request", cls: "text-success", label: "Open pull request" };
  }
  if (h.state === "open") return { name: "issue-opened", cls: "text-success", label: "Open issue" };
  if (h.state_reason === "not_planned" || h.state_reason === "duplicate") return { name: "skip", cls: "muted", label: "Closed as not planned" };
  return { name: "issue-closed", cls: "done", label: "Closed issue" };
}
</script>

<template>
  <div class="container page stack">
    <form class="box query" role="search" @submit.prevent="go({ q: field.trim() })">
      <div class="row">
        <label for="sq" class="sr-only">Search</label>
        <input id="sq" ref="input" v-model="field" class="input grow" type="search" name="q" placeholder="Search Hagane" autocomplete="off" maxlength="256" />
        <button type="submit" class="btn"><Icon name="search" />Search</button>
      </div>
      <p class="hint small muted">
        <span>Filters:</span>
        <button v-for="f in filters" :key="f" type="button" class="filter mono" @click="addFilter(f)">{{ f }}</button>
      </p>
    </form>

    <nav class="tabs" aria-label="What to search">
      <RouterLink
        v-for="t in TABS"
        :key="t.type"
        :to="searchLink(q, t.type)"
        class="tab"
        :class="{ active: t.type === type }"
        :aria-current="t.type === type ? 'page' : undefined"
      >
        <Icon :name="t.icon" /><span class="long">{{ t.label }}</span><span class="short" aria-hidden="true">{{ t.short }}</span>
        <span v-if="t.type === type && total !== undefined && type !== 'code'" class="counter">{{ formatCount(total) }}</span>
      </RouterLink>
    </nav>

    <p v-if="!q" class="box box-empty">Type what to find above. Pick a filter to narrow it.</p>

    <section v-else-if="type === 'issues'" class="box" aria-label="Issues and pull requests">
      <ErrorState v-if="issues.error" :error="issues.error" />
      <Loading v-else-if="issues.loading" />
      <p v-else-if="!issues.items.length" class="box-empty">No issues or pull requests match.</p>
      <ul v-else class="list">
        <li v-for="h in issues.items" :key="h.id" class="box-row hit">
          <Icon :name="hitIcon(h).name" :class="hitIcon(h).cls" :label="hitIcon(h).label" />
          <div class="main">
            <p class="h">
              <RouterLink :to="repoLink(hitRepo(h))" class="link-plain muted">{{ h.repository.owner }}/{{ h.repository.name }}</RouterLink>
              <RouterLink :to="hitLink(h)" class="title">{{ h.title }}</RouterLink>
            </p>
            <p class="muted small">
              #{{ h.number }}
              <template v-if="h.state === 'open'">opened <RelTime :at="h.created_at" /></template>
              <template v-else-if="h.closed_at">{{ h.merged ? "merged" : "closed" }} <RelTime :at="h.closed_at" /></template>
              <template v-if="h.author"> by {{ h.author.login }}</template>
            </p>
          </div>
          <span v-if="h.comments" class="comments muted small" :aria-label="`${h.comments} comment${h.comments === 1 ? '' : 's'}`"><Icon name="comment" />{{ h.comments }}</span>
        </li>
      </ul>
      <LoadMore v-if="issues.next" :loading="issues.loadingMore" @more="issues.more" />
    </section>

    <template v-else-if="type === 'repositories'">
      <RepoList :repos="repos" empty="No repositories match." full />
    </template>

    <section v-else-if="type === 'orgs'" class="box" aria-label="Organizations">
      <ErrorState v-if="orgs.error" :error="orgs.error" />
      <Loading v-else-if="orgs.loading" />
      <p v-else-if="!orgs.items.length" class="box-empty">No organizations match.</p>
      <ul v-else class="list">
        <li v-for="o in orgs.items" :key="o.id" class="box-row">
          <Avatar :name="o.login" :src="o.avatar_url" :size="32" square />
          <div class="main">
            <RouterLink :to="ownerLink(o.login)" class="title">{{ o.login }}</RouterLink>
            <p v-if="o.name && o.name !== o.login" class="muted small">{{ o.name }}</p>
          </div>
        </li>
      </ul>
      <LoadMore v-if="orgs.next" :loading="orgs.loadingMore" @more="orgs.more" />
    </section>

    <section v-else class="box" aria-labelledby="code-h">
      <header class="box-header">
        <h2 id="code-h" class="h">{{ meaning ? "Declarations closest to what you asked" : "Lines that match" }}</h2>
        <span class="spacer" />
        <div class="modes" role="group" aria-label="Search code by">
          <button type="button" class="btn btn-small" :aria-pressed="!meaning" @click="go({ meaning: false })">Text</button>
          <button type="button" class="btn btn-small" :aria-pressed="meaning" @click="go({ meaning: true })">Meaning</button>
        </div>
      </header>
      <p v-if="codeUnavailable" class="box-empty">This Hagane has no embedding model, so code can't be searched by meaning. Search its text instead.</p>
      <ErrorState v-else-if="code.error" :error="code.error" />
      <Loading v-else-if="code.loading" />
      <template v-else-if="code.data?.kind === 'text'">
        <p class="box-row muted small note">{{ reposNote(code.data.repositories) }}</p>
        <p v-if="!code.data.items.length" class="box-empty">No line of code matches.</p>
        <div v-for="g in fileRuns" :key="g.key" class="file-run">
          <RouterLink :to="blobLink(g.repo, g.ref, g.file)" class="box-row file-head mono small">
            <Icon name="file" /><span class="ellipsis">{{ g.repo.owner }}/{{ g.repo.repo }} · {{ g.file }}</span>
          </RouterLink>
          <div class="scroll">
            <table class="code-table">
              <tbody>
                <tr v-for="m in g.matches" :key="m.line">
                  <td class="code-num">
                    <RouterLink :to="blobLink(g.repo, m.ref, m.file, m.line)" :aria-label="`${m.file} line ${m.line}`">{{ m.line }}</RouterLink>
                  </td>
                  <td class="code-line">{{ m.text }}</td>
                  <td class="in">
                    <RouterLink v-if="m.node" :to="graphNodeLink(g.repo, m.node, m.ref)" class="small ellipsis" :title="m.node">{{ keyName(m.node) }}</RouterLink>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
        <p v-if="code.data.capped" class="box-row muted small">More lines match than are shown: narrow it with repo:, org: or path:.</p>
      </template>
      <template v-else-if="code.data?.kind === 'meaning'">
        <p class="box-row muted small note">
          {{ reposNote(code.data.repositories) }}
          <template v-if="code.data.pending_embeddings"> · {{ formatCount(code.data.pending_embeddings) }} declarations still being indexed</template>
        </p>
        <p v-if="!code.data.items.length" class="box-empty">No declaration is close to that.</p>
        <ul v-else class="list">
          <li v-for="m in code.data.items" :key="`${m.repository.owner}/${m.repository.name}:${m.node.key}`" class="box-row hit">
            <Icon name="code" class="muted" />
            <div class="main">
              <p class="h">
                <RouterLink :to="graphNodeLink({ owner: m.repository.owner, repo: m.repository.name }, m.node.key, m.ref)" class="title mono">{{ m.node.qualified_name || m.node.name }}</RouterLink>
                <span class="tag tag-outline">{{ m.node.kind }}</span>
              </p>
              <p class="muted small ellipsis">
                {{ m.repository.owner }}/{{ m.repository.name }} ·
                <RouterLink :to="blobLink({ owner: m.repository.owner, repo: m.repository.name }, m.ref, m.node.file, m.node.start_line)" class="link-plain mono">
                  {{ m.node.file }}<template v-if="m.node.start_line">:{{ m.node.start_line }}</template>
                </RouterLink>
              </p>
              <p v-if="m.node.summary" class="small">{{ m.node.summary }}</p>
            </div>
          </li>
        </ul>
      </template>
    </section>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 0 var(--space-2);
}

.query {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  padding: var(--space-3);
}

.row {
  display: flex;
  gap: var(--space-2);
}

.grow {
  flex: 1;
  min-width: 0;
}

.hint {
  margin: 0;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-1) var(--space-2);
}

.filter {
  padding: 1px 6px;
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
  background: var(--color-surface-inset);
  color: var(--color-text-default);
  font-size: var(--font-size-small);
  cursor: pointer;
}

.filter:hover {
  border-color: var(--color-accent-border);
}

.tabs {
  overflow-x: auto;
}

.short {
  display: none;
}

@media (max-width: 767.98px) {
  .long {
    position: absolute;
    width: 1px;
    height: 1px;
    overflow: hidden;
    clip-path: inset(50%);
    white-space: nowrap;
  }

  .short {
    display: inline;
  }
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.hit {
  align-items: flex-start;
}

.hit > :first-child {
  margin-top: 3px;
}

.main {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.main p {
  margin: 0;
}

.title {
  font-weight: var(--font-weight-semibold);
  color: var(--color-text-strong);
  overflow-wrap: anywhere;
}

.merged {
  color: var(--color-text-link);
}

.done {
  color: var(--color-text-secondary);
}

.comments {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}

.spacer {
  flex: 1;
}

.modes {
  display: flex;
  gap: var(--space-1);
}

.modes .btn[aria-pressed="true"] {
  background: var(--color-surface-box-header);
  font-weight: var(--font-weight-semibold);
  box-shadow: inset 0 -2px 0 var(--color-accent-bg);
}

.note {
  margin: 0;
}

.file-head {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  min-width: 0;
  background: var(--color-surface-inset);
  color: var(--color-text-default);
}

.scroll {
  overflow-x: auto;
}

.scroll .code-line {
  white-space: pre;
}

.in {
  max-width: 220px;
  padding-right: var(--space-3);
  text-align: right;
}

@media (max-width: 767.98px) {
  .in {
    display: none;
  }
}
</style>
