<script setup lang="ts">
// A repo's or an org's rulesets: name, what they do, where, and whether
// they're on. For a repo, a branch's rules from every level, to check.
import { ref } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { usePaged } from "@/lib/paged";
import { ruleLabel, summary } from "@/lib/rulesets";
import type { RulesetScope } from "@/lib/rulesetScope";

const props = defineProps<{ scope: RulesetScope; scopeKey: string; canWrite: boolean }>();
const sets = usePaged(() => props.scopeKey, (cursor) => props.scope.list(cursor));
const enforcement: Record<string, string> = { active: "Active", evaluate: "Evaluate", disabled: "Off" };

// What applies to a branch, from the repo, its org and the enterprise.
const ref_ = ref("");
const checked = ref("");
const error = ref("");
const applied = useLoad(checked, () =>
  checked.value && props.scope.repo
    ? call(api.GET("/repos/{owner}/{repo}/rules", { params: { path: props.scope.repo, query: { ref: checked.value } } })).catch((e) => {
        error.value = failure(e);
        return undefined;
      })
    : Promise.resolve(undefined),
);
const check = () => {
  error.value = "";
  checked.value = ref_.value.trim();
};
const levelWords: Record<string, string> = { repo: "this repository", org: "the organization", enterprise: "the enterprise" };
</script>

<template>
  <div class="stack">
    <section class="box" aria-labelledby="rs-h">
      <header class="box-header head">
        <h2 id="rs-h" class="h">Rulesets</h2>
        <RouterLink v-if="canWrite" :to="scope.link()" class="btn btn-small btn-primary">New ruleset</RouterLink>
      </header>
      <p class="intro small secondary">
        Rules for branches and tags: what it takes to merge, and what nobody may do to them.<template v-if="scope.org">
          They apply to the {{ scope.noun ?? "organization" }}'s repositories you choose.</template
        >
      </p>
      <ErrorState v-if="sets.error" :error="sets.error" />
      <Loading v-else-if="sets.loading" />
      <p v-else-if="!sets.items.length" class="box-empty">No rulesets yet.</p>
      <ul v-else class="list">
        <li v-for="r in sets.items" :key="r.id" class="box-row row ruleset">
          <Icon name="shield-lock" class="muted" />
          <div class="grow">
            <p>
              <RouterLink :to="scope.link(r.id)" class="strong">{{ r.name }}</RouterLink>
              <span class="tag tag-outline" :class="r.enforcement">{{ enforcement[r.enforcement] }}</span>
              <span v-if="r.target === 'tag'" class="tag tag-outline">Tags</span>
            </p>
            <p class="small secondary ellipsis">{{ summary(r) }}</p>
          </div>
        </li>
      </ul>
      <LoadMore v-if="sets.next" :loading="sets.loadingMore" @more="sets.more" />
    </section>

    <section v-if="scope.repo" class="box" aria-labelledby="rs-check-h">
      <h2 id="rs-check-h" class="box-header h">Rules on a branch</h2>
      <form class="pad field-row note" @submit.prevent="check">
        <label for="rs-ref" class="sr-only">Branch or tag</label>
        <input id="rs-ref" v-model="ref_" class="input mono grow" placeholder="main" autocomplete="off" spellcheck="false" />
        <button type="submit" class="btn" :disabled="!ref_.trim()">Check</button>
      </form>
      <p class="pad small secondary note">Every ruleset that applies, from this repository, its organization and the enterprise.</p>
      <p v-if="error" class="pad text-danger" role="alert">{{ error }}</p>
      <template v-else-if="checked && applied.data">
        <p v-if="!applied.data.rules.length" class="box-empty">No rules apply to {{ checked }}.</p>
        <ul v-else class="list" :aria-label="`Rules on ${checked}`">
          <li v-for="(a, i) in applied.data.rules" :key="i" class="box-row row applied">
            <span class="grow"><strong>{{ ruleLabel(a.type) }}</strong> <span class="small secondary">from {{ a.ruleset }}, set by {{ levelWords[a.level] }}</span></span>
            <span v-if="a.enforcement === 'evaluate'" class="tag tag-outline">Evaluate only</span>
            <span v-if="a.bypassed" class="tag tag-outline">You may bypass</span>
          </li>
        </ul>
      </template>
    </section>
  </div>
</template>

<style scoped>
.head {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.intro {
  margin: 0;
  padding: var(--space-3) var(--space-4);
  border-bottom: var(--border-width) solid var(--color-border-subtle);
}

.pad {
  margin: 0;
  padding: var(--space-3) var(--space-4);
}

.note {
  border-bottom: var(--border-width) solid var(--color-border-subtle);
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.row {
  gap: var(--space-3);
}

.row p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}

.tag.active {
  color: var(--color-success-text);
}

.tag.evaluate {
  color: var(--color-attention-text);
}
</style>
