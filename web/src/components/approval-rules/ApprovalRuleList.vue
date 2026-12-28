<script setup lang="ts">
// Approval rules, a repository's (with those it inherits from its org) or
// an org's: named rules, each with its own approvers. A pull request a rule
// applies to (its base is one of the rule's branches, and it changes one
// of its paths) merges only once that many of the rule's people and teams'
// members have approved it, on top of the rulesets. An org's rule applies
// to the repositories it names; they show it and only the org changes it.
import { computed, ref } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";

type Rule = components["schemas"]["ApprovalRule"];
type Pushers = components["schemas"]["PusherApprovals"];

const props = defineProps<{ owner: string; repo?: string; canWrite: boolean }>();
const isOrg = computed(() => !props.repo);
const round = ref(0);
const list = useLoad(
  () => `${props.owner}/${props.repo ?? ""}#${round.value}`,
  () =>
    props.repo
      ? call(api.GET("/repos/{owner}/{repo}/approval-rules", { params: { path: { owner: props.owner, repo: props.repo } } }))
      : call(api.GET("/orgs/{org}/approval-rules", { params: { path: { org: props.owner } } })),
);
// A repository's own rules are its to change; inherited ones are the org's.
const editable = (r: Rule) => props.canWrite && (isOrg.value || r.level === "repo");

// The form: a new rule (editing "") or the rule of that id.
const editing = ref<string | null>(null);
const name = ref("");
const required = ref(1);
const users = ref("");
const teams = ref("");
const branches = ref("");
const paths = ref("");
const pushers = ref<Pushers>("count");
const repos = ref("");
const reposExcept = ref("");
const busy = ref(false);
const error = ref("");
const removing = ref("");
const split = (s: string) =>
  s
    .split(/[\s,]+/)
    .map((x) => x.trim().replace(/^@/, ""))
    .filter(Boolean);

function open(r?: Rule) {
  editing.value = r?.id ?? "";
  name.value = r?.name ?? "";
  required.value = r?.required_approvals ?? 1;
  users.value = r?.users.map((u) => u.login).join(", ") ?? "";
  teams.value = r?.teams.map((t) => t.slug).join(", ") ?? "";
  branches.value = r?.branches.join(", ") ?? "";
  paths.value = r?.paths.join("\n") ?? "";
  pushers.value = r?.pusher_approvals ?? "count";
  repos.value = r?.repository_name?.include.filter((p) => p !== "~ALL").join(", ") ?? "";
  reposExcept.value = r?.repository_name?.exclude?.join(", ") ?? "";
  error.value = "";
}

async function save() {
  busy.value = true;
  error.value = "";
  const body = {
    name: name.value.trim(),
    required_approvals: required.value,
    users: split(users.value),
    teams: split(teams.value),
    branches: split(branches.value),
    paths: split(paths.value),
    pusher_approvals: pushers.value,
  };
  // An org's rule: its repositories by name, every one when none is given.
  const include = split(repos.value);
  const orgBody = { ...body, repository_name: { include: include.length ? include : ["~ALL"], exclude: split(reposExcept.value) } };
  try {
    if (props.repo) {
      const path = { owner: props.owner, repo: props.repo };
      if (editing.value) {
        await call(api.PATCH("/repos/{owner}/{repo}/approval-rules/{rule_id}", { params: { path: { ...path, rule_id: editing.value } }, body }));
      } else {
        await call(api.POST("/repos/{owner}/{repo}/approval-rules", { params: { path }, body }));
      }
    } else if (editing.value) {
      await call(api.PATCH("/orgs/{org}/approval-rules/{rule_id}", { params: { path: { org: props.owner, rule_id: editing.value } }, body: orgBody }));
    } else {
      await call(api.POST("/orgs/{org}/approval-rules", { params: { path: { org: props.owner } }, body: orgBody }));
    }
    editing.value = null;
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}

async function remove(id: string) {
  busy.value = true;
  error.value = "";
  try {
    if (props.repo) {
      await done(api.DELETE("/repos/{owner}/{repo}/approval-rules/{rule_id}", { params: { path: { owner: props.owner, repo: props.repo, rule_id: id } } }));
    } else {
      await done(api.DELETE("/orgs/{org}/approval-rules/{rule_id}", { params: { path: { org: props.owner, rule_id: id } } }));
    }
    removing.value = "";
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}

const who = (r: Rule) => [...r.users.map((u) => `@${u.login}`), ...r.teams.map((t) => `${t.name} (team)`)].join(", ");
const pusherText: Record<Pushers, string> = {
  count: "",
  except_last_pusher: "Not counting whoever pushed the head.",
  except_pushers: "Not counting anyone who pushed to the pull request.",
};
const where = (r: Rule) => {
  const n = r.repository_name;
  const p = r.repository_property;
  const parts: string[] = [];
  const named = n?.include.filter((x) => x !== "~ALL") ?? [];
  parts.push(named.length ? `In ${named.join(", ")}` : "In every repository");
  if (n?.exclude?.length) parts.push(`except ${n.exclude.join(", ")}`);
  if (p?.include?.length) parts.push(`with ${p.include.map((t) => `${t.name}: ${t.values.join(" or ")}`).join(", ")}`);
  if (p?.exclude?.length) parts.push(`without ${p.exclude.map((t) => `${t.name}: ${t.values.join(" or ")}`).join(", ")}`);
  return parts.join(", ") + ".";
};
</script>

<template>
  <div class="stack">
    <div>
      <h2 class="h1">Approval rules</h2>
      <p class="secondary intro">
        Each rule names who may approve for it and how many approvals it needs. A pull request it applies to merges only once every such rule has its approvals,
        as well as what the rulesets need, and opening one asks the rule's people and teams for their reviews. The author's own approval never counts, and a push
        takes approvals away when the base's rulesets dismiss stale reviews.
        <template v-if="isOrg">The org's rules apply to the repositories they name, which can't change them; a repository raises the bar with rules of its own.</template>
        <template v-else>Rules from the org apply here too, and only the org changes them.</template>
      </p>
    </div>
    <section class="box" aria-labelledby="ar-h">
      <header class="box-header head">
        <h3 id="ar-h" class="h">Rules</h3>
        <button v-if="props.canWrite && editing === null" type="button" class="btn btn-small btn-primary" @click="open()">New rule</button>
      </header>
      <form v-if="editing !== null" class="pad stack-sm note" :aria-label="editing ? 'Change the rule' : 'New rule'" @submit.prevent="save">
        <div class="field-row">
          <div class="field grow">
            <label for="ar-name">Name</label>
            <input id="ar-name" v-model="name" class="input" maxlength="100" required placeholder="Security" />
          </div>
          <div class="field">
            <label for="ar-required">Approvals needed</label>
            <input id="ar-required" v-model.number="required" class="input num" type="number" min="0" max="20" required />
          </div>
        </div>
        <p class="help small secondary">0 makes the rule optional: it shows on pull requests and blocks nothing.</p>
        <div class="field">
          <label for="ar-users">People</label>
          <input id="ar-users" v-model="users" class="input" placeholder="alice, bob" autocomplete="off" />
          <p class="help small secondary">
            Logins, separated by commas. <template v-if="isOrg">Only members of the org.</template><template v-else>Only those who can review this repository's pull requests.</template>
          </p>
        </div>
        <div class="field">
          <label for="ar-teams">Teams</label>
          <input id="ar-teams" v-model="teams" class="input" placeholder="security" autocomplete="off" />
          <p class="help small secondary">Slugs of the org's teams. Members of the teams below them count too.</p>
        </div>
        <div class="field">
          <label for="ar-branches">Branches</label>
          <input id="ar-branches" v-model="branches" class="input mono" placeholder="~DEFAULT_BRANCH, release/*" autocomplete="off" />
          <p class="help small secondary">The base branches it applies to, as in rulesets. Empty: every branch.</p>
        </div>
        <div class="field">
          <label for="ar-paths">Paths</label>
          <textarea id="ar-paths" v-model="paths" class="input mono" rows="3" spellcheck="false" placeholder="auth/**&#10;**/*.sql" />
          <p class="help small secondary">One glob a line: <span class="mono">*</span> within a directory, <span class="mono">**</span> across them. Empty: every pull request.</p>
        </div>
        <div class="field">
          <label for="ar-pushers">Approvals from those who pushed</label>
          <select id="ar-pushers" v-model="pushers" class="input">
            <option value="count">Count them</option>
            <option value="except_last_pusher">Don't count whoever pushed the head</option>
            <option value="except_pushers">Don't count anyone who pushed to it</option>
          </select>
          <p class="help small secondary">As GitHub's "most recent reviewable push" setting, or stricter. Pushes count from when they were made, not commit authors.</p>
        </div>
        <template v-if="isOrg">
          <div class="field">
            <label for="ar-repos">Repositories</label>
            <input id="ar-repos" v-model="repos" class="input mono" placeholder="api-*, web" autocomplete="off" />
            <p class="help small secondary">Name patterns, as in rulesets. Empty: every repository of the org.</p>
          </div>
          <div class="field">
            <label for="ar-repos-except">Except</label>
            <input id="ar-repos-except" v-model="reposExcept" class="input mono" placeholder="sandbox-*" autocomplete="off" />
          </div>
        </template>
        <div class="form-actions">
          <button type="submit" class="btn btn-primary" :disabled="busy || !name.trim()">{{ editing ? "Save rule" : "Add rule" }}</button>
          <button type="button" class="btn" @click="editing = null">Cancel</button>
        </div>
      </form>
      <p v-if="error" class="text-danger pad err" role="alert">{{ error }}</p>
      <ErrorState v-if="list.error" :error="list.error" />
      <Loading v-else-if="!list.data" />
      <p v-else-if="!list.data.items.length" class="box-empty">No approval rules.</p>
      <ul v-else class="list">
        <li v-for="r in list.data.items" :key="r.id" class="box-row row">
          <Icon name="people" class="muted" />
          <div class="grow">
            <p>
              <strong>{{ r.name }}</strong>
              <span class="tag tag-outline">{{ r.required_approvals ? `${r.required_approvals} needed` : "Optional" }}</span>
              <span v-if="!isOrg && r.level === 'org'" class="tag tag-outline">From {{ r.source || "the org" }}</span>
            </p>
            <p v-if="isOrg" class="small secondary">{{ where(r) }}</p>
            <p class="small secondary">From {{ who(r) || "nobody yet" }}</p>
            <p class="small secondary">
              <template v-if="r.branches.length">Into <span class="mono">{{ r.branches.join(", ") }}</span></template><template v-else>Into any branch</template>;
              <template v-if="r.paths.length">changing <span class="mono">{{ r.paths.join(", ") }}</span></template><template v-else>any change</template>.
              {{ pusherText[r.pusher_approvals] }}
            </p>
          </div>
          <template v-if="editable(r)">
            <button type="button" class="btn btn-small" :aria-label="`Change ${r.name}`" @click="open(r)">Edit</button>
            <button v-if="removing !== r.id" type="button" class="btn btn-small" :aria-label="`Delete ${r.name}`" @click="removing = r.id">Delete</button>
            <span v-else class="field-row">
              <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="remove(r.id)">Delete rule</button>
              <button type="button" class="btn btn-small" @click="removing = ''">Cancel</button>
            </span>
          </template>
        </li>
      </ul>
    </section>
  </div>
</template>

<style scoped>
.stack {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
}

.h1 {
  margin: 0 0 var(--space-2);
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro {
  margin: 0;
}

.head {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.pad {
  padding: var(--space-4);
}

.err {
  margin: 0;
}

.note {
  border-bottom: var(--border-width) solid var(--color-border-subtle);
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.stack-sm p {
  margin: 0;
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.row {
  gap: var(--space-3);
  align-items: flex-start;
}

.row p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}

.num {
  width: 6rem;
}
</style>
