<script setup lang="ts">
// An org's or a user's soft-deleted repositories that the viewer may
// restore (repo.restore), by name, each
// with when it was deleted and a Restore button.
import { ref } from "vue";
import { api } from "@/api/client";
import type { Repository } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import LoadMore from "@/components/LoadMore.vue";
import RelTime from "@/components/RelTime.vue";
import { repoLink } from "@/lib/links";
import { call } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { usePaged } from "@/lib/paged";

const props = defineProps<{ owner: { kind: "org" | "user"; login: string } }>();

const repos = usePaged(
  () => `${props.owner.kind}:${props.owner.login}`,
  (cursor) => {
    const query = { state: "deleted" as const, limit: 50, ...(cursor ? { cursor } : {}) };
    return props.owner.kind === "org"
      ? call(api.GET("/orgs/{org}/repos", { params: { path: { org: props.owner.login }, query } }))
      : call(api.GET("/users/{login}/repos", { params: { path: { login: props.owner.login }, query } }));
  },
);

const busy = ref("");
const err = ref("");
const restored = ref<Repository[]>([]);
async function restore(r: Repository) {
  busy.value = r.name;
  err.value = "";
  try {
    const back = await call(api.POST("/repos/{owner}/{repo}/restore", { params: { path: { owner: props.owner.login, repo: r.name } } }));
    repos.items.splice(repos.items.indexOf(r), 1);
    restored.value.unshift(back);
  } catch (e) {
    err.value = `${r.name}: ${failure(e)}`;
  } finally {
    busy.value = "";
  }
}
</script>

<template>
  <div class="stack-sm">
    <p v-for="r in restored" :key="r.id" class="box box-row notice small" role="status">
      <Icon name="check" class="text-success" />
      <span><RouterLink :to="repoLink({ owner: owner.login, repo: r.name })" class="strong">{{ owner.login }}/{{ r.name }}</RouterLink> is restored.</span>
    </p>
    <p v-if="err" class="text-danger small" role="alert">{{ err }}</p>
    <ErrorState v-if="repos.error" :error="repos.error" />
    <Loading v-else-if="repos.loading" />
    <p v-else-if="!repos.items.length" class="box box-empty">No deleted repositories you can restore.</p>
    <ul v-else class="box list" aria-label="Deleted repositories">
      <li v-for="r in repos.items" :key="r.id" class="box-row item">
        <Icon name="repo" class="muted" />
        <div class="grow">
          <div>
            <strong>{{ owner.login }}/{{ r.name }}</strong>
            <span class="tag tag-outline vis">{{ r.visibility }}</span>
          </div>
          <div class="muted small">
            <template v-if="r.description">{{ r.description }} · </template>
            Deleted <RelTime v-if="r.deleted_at" :at="r.deleted_at" />
          </div>
        </div>
        <button type="button" class="btn btn-small" :disabled="!!busy" @click="restore(r)">{{ busy === r.name ? "Restoring…" : "Restore" }}</button>
      </li>
    </ul>
    <LoadMore v-if="repos.next" :loading="repos.loadingMore" @more="repos.more" />
  </div>
</template>

<style scoped>
.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.item {
  display: flex;
  align-items: center;
  gap: var(--space-3);
}

.grow {
  flex: 1;
  min-width: 0;
}

.vis {
  margin-left: var(--space-2);
  text-transform: capitalize;
}

.notice {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  margin: 0;
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}
</style>
