<script setup lang="ts">
// The end of every file change made here: a message, and whether it goes on
// the branch or on a new one with a pull request. Where a ruleset wants a
// pull request, only the second is offered.
import { refusesWrites } from "@/lib/maintenance";
import { maintenance } from "@/lib/readonly";
import { computed, reactive, ref, watch } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import Icon from "@/components/Icon.vue";
import { commitFiles } from "@/lib/commitFiles";
import { branchName, type CommitChange } from "@/lib/edit";
import { compareLink } from "@/lib/links";
import { ApiError, call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { useRepo } from "@/lib/repo";
import { session } from "@/lib/session";
import type { RouteLocationRaw } from "vue-router";

const props = defineProps<{
  branch: string;
  /** The commit the change was made against; empty in a repo with none. */
  head: string;
  /** The message when none is written. */
  subject: string;
  /** Why it can't be committed yet, or "". */
  blocked: string;
  changes: () => Promise<CommitChange[]>;
  /** Where to go after committing to the branch itself. */
  after: (commit: string) => RouteLocationRaw;
}>();
const emit = defineEmits<{ committed: [] }>();

const router = useRouter();
const { ref: repoRef, repo } = useRepo();
const rules = useLoad(
  () => [repoRef.value, props.branch],
  () => call(api.GET("/repos/{owner}/{repo}/rules", { params: { path: repoRef.value, query: { ref: props.branch } } })),
);
const refusing = computed(() =>
  rules.data?.rules.find((r) => ["pull_request", "update"].includes(r.type) && r.enforcement === "active" && !r.bypassed),
);
const form = reactive({ subject: "", body: "", where: "branch" as "branch" | "new", name: "" });
watch(
  refusing,
  (r) => {
    if (r && props.head) form.where = "new";
  },
  { immediate: true },
);
form.name = branchName(session.user?.login ?? "edit", props.branch, 1 + Math.floor(Math.random() * 9999));

const busy = ref(false);
const error = ref("");
const stale = ref(false);
async function submit() {
  busy.value = true;
  error.value = "";
  stale.value = false;
  try {
    const body = form.body.trim();
    const made = await commitFiles(
      repoRef.value,
      {
        base: props.branch,
        head: props.head,
        newBranch: form.where === "new" ? form.name.trim() : "",
        message: (form.subject.trim() || props.subject) + (body ? `\n\n${body}` : ""),
      },
      await props.changes(),
    );
    emit("committed");
    if (form.where === "new" && repo.data?.viewer_permissions?.includes("repo.pulls.create")) {
      const to = compareLink(repoRef.value, props.branch, made.branch) as { query: Record<string, string> };
      await router.push({ ...to, query: { ...to.query, open: "1" } } as RouteLocationRaw);
    } else {
      await router.push(form.where === "new" ? compareLink(repoRef.value, props.branch, made.branch) : props.after(made.commit_id));
    }
  } catch (e) {
    stale.value = e instanceof ApiError && e.problem?.code === "file_changed";
    error.value = e instanceof ApiError ? failure(e) : e instanceof Error ? e.message : failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <form class="box pad stack-sm" aria-labelledby="commit-h" @submit.prevent="submit">
    <h2 id="commit-h" class="h">Commit</h2>
    <div class="field">
      <label for="commit-subject">Message</label>
      <input id="commit-subject" v-model="form.subject" class="input" maxlength="200" :placeholder="subject" autocomplete="off" />
    </div>
    <div class="field">
      <label for="commit-body">Description <span class="muted">(optional)</span></label>
      <textarea id="commit-body" v-model="form.body" class="input" rows="3" maxlength="60000" />
    </div>
    <fieldset v-if="head" class="plain stack-sm">
      <legend class="sr-only">Where to commit</legend>
      <label class="choice">
        <input v-model="form.where" type="radio" name="commit-where" value="branch" :disabled="!!refusing" />
        <span>
          <span>Commit to <span class="mono">{{ branch }}</span></span>
          <span v-if="refusing" class="help small secondary">The ruleset {{ refusing.ruleset }} doesn't let you change this branch directly.</span>
        </span>
      </label>
      <label class="choice">
        <input v-model="form.where" type="radio" name="commit-where" value="new" />
        <span>Commit to a new branch and open a pull request</span>
      </label>
      <div v-if="form.where === 'new'" class="field">
        <label for="commit-branch">New branch</label>
        <input id="commit-branch" v-model="form.name" class="input mono" required maxlength="255" spellcheck="false" autocomplete="off" />
      </div>
    </fieldset>
    <div class="form-actions">
      <button type="submit" class="btn btn-primary" :disabled="busy || !!blocked || refusesWrites(maintenance)">
        <Icon :name="form.where === 'new' ? 'git-pull-request' : 'git-commit'" />{{ busy ? "Committing…" : "Commit" }}
      </button>
      <slot name="cancel" />
      <span v-if="blocked" class="small secondary" role="status">{{ blocked }}</span>
    </div>
    <p v-if="error" class="text-danger" role="alert">
      {{ error }}
      <slot v-if="stale" name="stale" />
    </p>
  </form>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.pad {
  padding: var(--space-4);
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.plain {
  margin: 0;
  padding: 0;
  border: 0;
}
</style>
