<script setup lang="ts">
// Org settings › Imports: repositories brought here from another forge.
import { computed } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import LoadMore from "@/components/LoadMore.vue";
import RelTime from "@/components/RelTime.vue";
import { plural } from "@/lib/format";
import { stateText } from "@/lib/imports";
import { useOrg } from "@/lib/org";
import { usePaged } from "@/lib/paged";
import { call } from "@/lib/load";

const { login, can } = useOrg();
const write = computed(() => can("org.imports.write"));
const imports = usePaged(login, (cursor) => call(api.GET("/orgs/{org}/imports", { params: { path: { org: login.value }, query: cursor ? { cursor } : {} } })));
</script>

<template>
  <div class="stack">
    <div class="head">
      <div>
        <h2 class="h-section">Imports</h2>
        <p class="muted small intro">Bring repositories here from GitHub, GitLab, Gitea or Forgejo: their code, issues, pull or merge requests and more. What arrives stays closed until you finish the import.</p>
      </div>
      <RouterLink v-if="write" :to="{ name: 'org-import-new', params: { org: login } }" class="btn btn-primary"><Icon name="plus" />New import</RouterLink>
    </div>
    <ErrorState v-if="imports.error" :error="imports.error" />
    <Loading v-else-if="imports.loading" />
    <p v-else-if="!imports.items.length" class="box box-empty">Nothing has been imported yet.</p>
    <ul v-else class="box list">
      <li v-for="i in imports.items" :key="i.id" class="box-row">
        <p>
          <RouterLink :to="{ name: 'org-import', params: { org: login, id: i.id } }" class="strong">{{ plural(i.repo_count, "repository", "repositories") }}</RouterLink>
          from {{ i.connection || i.host.replace("https://", "") }}
          {{ " " }}<span class="tag tag-outline">{{ stateText(i) }}</span>
        </p>
        <p class="small secondary">
          By {{ i.created_by?.login ?? "someone since deleted" }} <RelTime :at="i.created_at" /><template v-if="i.failed_count">
            · <span class="text-danger">{{ i.failed_count }} failed</span></template
          >
        </p>
      </li>
      <LoadMore v-if="imports.next" :loading="imports.loadingMore" @more="imports.more" />
    </ul>
  </div>
</template>

<style scoped>
.head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: var(--space-3);
}

.head .btn {
  flex: none;
}

.intro,
.box-row p {
  margin: var(--space-1) 0 0;
}

.box-row {
  display: block;
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}
</style>
