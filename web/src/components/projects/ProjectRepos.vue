<script setup lang="ts">
// A project's linked repositories (PL8): repos of its own owner, on whose
// Projects tab it shows. Its admins link and unlink one they change the
// settings of; the list shows only the repos you can read.
import { computed, ref } from "vue";
import { api } from "@/api/client";
import type { Project, Repository } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { repoLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { linkRepo, projectRepos, refusal, unlinkRepo, type ProjectAt } from "@/lib/projectCalls";

const props = defineProps<{ at: ProjectAt; project: Project; canAdmin: boolean }>();
const tick = ref(0);
const linked = useLoad(
  () => `${props.at.owner}/${props.at.project_number}:${tick.value}`,
  () => projectRepos(props.at),
);
// The owner's repos whose settings you change, to offer.
const owned = useLoad(
  () => (props.canAdmin ? props.project.owner.login : ""),
  async (): Promise<Repository[]> => {
    if (!props.canAdmin) return [];
    const login = props.project.owner.login;
    const page =
      props.project.owner.kind === "org"
        ? await call(api.GET("/orgs/{org}/repos", { params: { path: { org: login }, query: { limit: 100 } } }))
        : await call(api.GET("/users/{login}/repos", { params: { path: { login }, query: { limit: 100 } } }));
    return page.items.filter((r) => r.viewer_permissions?.includes("repo.settings.write"));
  },
);
const offered = computed(() => (owned.data ?? []).filter((r) => !(linked.data ?? []).some((l) => l.id === r.id)));

const name = ref("");
const busy = ref(false);
const error = ref("");
const status = ref("");
async function act(f: () => Promise<unknown>, ok: string) {
  busy.value = true;
  error.value = "";
  status.value = "";
  try {
    await f();
    status.value = ok;
    tick.value++;
  } catch (e) {
    error.value = refusal(e);
  } finally {
    busy.value = false;
  }
}
const link = () => {
  const n = name.value.trim();
  if (!n) return;
  void act(async () => {
    await linkRepo(props.at, n);
    name.value = "";
  }, `Linked ${n}.`);
};
const unlink = (r: Repository) => act(() => unlinkRepo(props.at, r.name), `Unlinked ${r.name}.`);
</script>

<template>
  <section class="stack" aria-labelledby="pr-head">
    <h2 id="pr-head" class="h-section">Linked repositories</h2>
    <p class="small muted">
      The project shows on these repos' Projects tab, to those who can read it. Only {{ project.owner.login }}'s repos are linked. Adding an issue to the project doesn't link its repo.
    </p>
    <p v-if="!canAdmin" class="small muted">Only the project's admins link and unlink repos.</p>
    <p v-if="error" class="text-danger small" role="alert">{{ error }}</p>
    <p v-if="status" class="small text-success" role="status">{{ status }}</p>
    <form v-if="canAdmin" class="box form" @submit.prevent="link">
      <div class="field">
        <label for="pr-name">Link a repository</label>
        <span class="field-row">
          <input id="pr-name" v-model="name" class="input" list="pr-offered" maxlength="100" :placeholder="`A repo of ${project.owner.login}'s`" autocomplete="off" />
          <datalist id="pr-offered">
            <option v-for="r in offered" :key="r.id" :value="r.name" />
          </datalist>
          <button type="submit" class="btn btn-primary" :disabled="busy || !name.trim()">Link</button>
        </span>
        <span class="small muted">Linking needs you to change the repo's settings too.</span>
      </div>
    </form>
    <div class="box">
      <ErrorState v-if="linked.error" :error="linked.error" />
      <Loading v-else-if="linked.loading && !linked.data" />
      <p v-else-if="!linked.data?.length" class="box-empty">No repos linked that you can see.</p>
      <ul v-else class="list">
        <li v-for="r in linked.data" :key="r.id" class="box-row">
          <Icon name="repo" class="muted" />
          <RouterLink :to="repoLink({ owner: r.owner.login, repo: r.name })" class="grow">{{ r.owner.login }}/{{ r.name }}</RouterLink>
          <span v-if="r.visibility !== 'public'" class="tag tag-outline small">{{ r.visibility }}</span>
          <button v-if="canAdmin" type="button" class="btn btn-small" :disabled="busy" @click="unlink(r)">Unlink</button>
        </li>
      </ul>
    </div>
  </section>
</template>

<style scoped>
.list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.grow {
  flex: 1;
  min-width: 0;
}
</style>
