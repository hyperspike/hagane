<script setup lang="ts">
// What closes what, for the sidebar: the issues a pull request closes when
// it merges, or the open pull requests that would close an issue. It takes
// no room when there are none.
import Icon from "@/components/Icon.vue";
import { issueLink, pullLink, type RepoRef } from "@/lib/links";
import { shortRef, splitName, type IssueLink } from "@/lib/refs";

const props = defineProps<{ repo: RepoRef; items: IssueLink[] | undefined; pulls?: boolean; merged?: boolean }>();
const to = (l: IssueLink) => (props.pulls ? pullLink(splitName(l.repository), l.number) : issueLink(splitName(l.repository), l.number));
</script>

<template>
  <section v-if="items?.length" class="side-section" aria-labelledby="s-closing">
    <h2 id="s-closing" class="h2">{{ pulls ? "Closed by" : merged ? "Named to close" : "Closes when merged" }}</h2>
    <ul class="list">
      <li v-for="l in items" :key="`${l.repository}#${l.number}`">
        <Icon v-if="pulls" name="git-pull-request" class="text-success" label="Open pull request" />
        <Icon v-else-if="l.state === 'open'" name="issue-opened" class="text-success" label="Open issue" />
        <Icon v-else name="issue-closed" class="done" label="Closed issue" />
        <div class="main">
          <RouterLink :to="to(l)" class="small">{{ l.title }}</RouterLink>
          <span class="muted small where">{{ shortRef(repo, splitName(l.repository), l.number) }}</span>
        </div>
      </li>
    </ul>
  </section>
</template>

<style scoped>
.h2 {
  margin: 0;
  font-size: var(--font-size-sm);
  font-weight: var(--font-weight-semibold);
}

.list {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  margin: 0;
  padding: 0;
  list-style: none;
}

.list li {
  display: flex;
  gap: var(--space-2);
}

.main {
  min-width: 0;
  overflow-wrap: anywhere;
}

.where {
  display: block;
}

.done {
  color: var(--color-text-secondary);
}
</style>
