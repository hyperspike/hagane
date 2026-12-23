<script setup lang="ts">
// Settings › Secret scanning: gitdb scans every push for credentials and
// refuses one that brings a credential unless its pusher bypasses it; a
// live gitdb or Hagane token is refused outright. This page shows what
// it found, closes findings, sets the repo's level, and approves a bypass
// on a restricted repo.
import { computed, ref } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { absoluteTime } from "@/lib/format";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { useRepo } from "@/lib/repo";

type Finding = components["schemas"]["SecretFinding"];
type Level = components["schemas"]["SecretScanning"]["protection_level"];
type Close = components["schemas"]["ResolveSecretFinding"]["state"];

const { ref: repoRef, repo } = useRepo();
const path = computed(() => ({ owner: repoRef.value.owner, repo: repoRef.value.repo }));
const can = (p: string) => !!repo.data?.viewer_permissions?.includes(p);
const round = ref(0);
const filter = ref<"" | "attention" | "closed">("attention");
const settings = useLoad(
  () => `${path.value.owner}/${path.value.repo}#${round.value}`,
  () => call(api.GET("/repos/{owner}/{repo}/secret-scanning", { params: { path: path.value } })),
);
const findings = useLoad(
  () => `${path.value.owner}/${path.value.repo}#f${round.value}`,
  () => call(api.GET("/repos/{owner}/{repo}/secret-scanning/findings", { params: { path: path.value } })),
);
const open = (f: Finding) => f.state === "open" || f.state === "bypassed";
const shown = computed(() => {
  const all = findings.data?.items ?? [];
  return filter.value === "attention" ? all.filter(open) : filter.value === "closed" ? all.filter((f) => !open(f) && f.state !== "blocked") : all;
});
const counts = computed(() => {
  const all = findings.data?.items ?? [];
  return { attention: all.filter(open).length, blocked: all.filter((f) => f.state === "blocked").length };
});
const stateWords: Record<Finding["state"], string> = {
  blocked: "Blocked",
  bypassed: "Bypassed",
  open: "Open",
  resolved: "Resolved",
  false_positive: "False positive",
  used_in_tests: "Used in tests",
  revoked: "Revoked",
};
const bypassWords: Record<string, string> = { tests: "used in tests", false_positive: "a false positive", fix_later: "to be fixed later" };
const categoryWords: Record<Finding["category"], string> = {
  credential: "Credential",
  generic: "Possible credential",
  pii: "Personal data",
  export_marker: "Export marking",
  gitdb_token: "gitdb token",
};
const closeWords: Record<Close, string> = { revoked: "Revoked: it no longer works", false_positive: "A false positive", used_in_tests: "Used in tests", resolved: "Resolved otherwise" };

const busy = ref(false);
const error = ref("");
const level = ref<Level | "">("");
async function setLevel(l: Level) {
  busy.value = true;
  error.value = "";
  try {
    await call(api.PUT("/repos/{owner}/{repo}/secret-scanning", { params: { path: path.value }, body: { protection_level: l } }));
    level.value = "";
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const closing = ref(0);
const closeAs = ref<Close>("revoked");
async function close(id: number) {
  busy.value = true;
  error.value = "";
  try {
    await done(api.PATCH("/repos/{owner}/{repo}/secret-scanning/findings/{finding_id}", { params: { path: { ...path.value, finding_id: id } }, body: { state: closeAs.value } }));
    closing.value = 0;
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const approving = ref(false);
const note = ref("");
const approval = ref<components["schemas"]["BypassApproval"]>();
async function approve() {
  busy.value = true;
  error.value = "";
  try {
    approval.value = await call(api.POST("/repos/{owner}/{repo}/secret-scanning/bypass-approvals", { params: { path: path.value }, body: note.value.trim() ? { note: note.value.trim() } : {} }));
    approving.value = false;
    note.value = "";
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div class="stack">
    <div>
      <h2 class="h1">Secret scanning</h2>
      <p class="secondary intro">
        Every push is scanned for credentials. A push that brings one is refused, unless its pusher bypasses it with a reason
        (<span class="mono">git push -o gitdb.secret-bypass=tests</span>, <span class="mono">false_positive</span> or <span class="mono">fix_later</span>), and a
        live gitdb or Hagane token is always refused. What gets in is listed here.
      </p>
    </div>
    <p v-if="error" class="text-danger err" role="alert">{{ error }}</p>

    <section class="box" aria-labelledby="ss-level">
      <header class="box-header head">
        <h3 id="ss-level" class="h">Protection</h3>
      </header>
      <ErrorState v-if="settings.error" :error="settings.error" />
      <Loading v-else-if="!settings.data" />
      <div v-else class="pad stack-sm">
        <fieldset class="levels" :disabled="busy || !can('repo.settings.write')">
          <legend class="sr-only">Protection level</legend>
          <label class="level">
            <input type="radio" name="level" value="standard" :checked="settings.data.protection_level === 'standard'" @change="setLevel('standard')" />
            <span>
              <strong>Standard</strong>
              <span class="small secondary">Credentials are refused unless bypassed with a reason. Personal data only opens a finding. A push too big to scan in time gets in and is scanned afterwards.</span>
            </span>
          </label>
          <label class="level">
            <input type="radio" name="level" value="restricted" :checked="settings.data.protection_level === 'restricted'" @change="setLevel('restricted')" />
            <span>
              <strong>Restricted</strong>
              <span class="small secondary">Personal data and export markings are refused too. A bypass also needs an admin's approval, and a push too big to scan is refused. The repository can't be public.</span>
            </span>
          </label>
        </fieldset>
        <template v-if="settings.data.protection_level === 'restricted' && can('repo.secretalerts.write')">
          <div v-if="approval" class="approval" role="status">
            <p><Icon name="check" class="text-success" /> Approved for one push, until {{ absoluteTime(approval.expires_at) }}. The pusher adds:</p>
            <pre class="mono small cmd">git push -o gitdb.secret-bypass=&lt;reason&gt; -o {{ approval.push_option }}</pre>
          </div>
          <form v-if="approving" class="stack-sm" aria-label="Approve a bypass" @submit.prevent="approve">
            <div class="field">
              <label for="ss-note">Why <span class="muted">(optional)</span></label>
              <input id="ss-note" v-model="note" class="input" maxlength="1000" placeholder="The key in ci.yml is rotated" />
            </div>
            <div class="form-actions">
              <button type="submit" class="btn btn-primary" :disabled="busy">Approve one push</button>
              <button type="button" class="btn" @click="approving = false">Cancel</button>
            </div>
          </form>
          <p v-else><button type="button" class="btn btn-small" @click="approving = true">Approve a bypass…</button></p>
        </template>
      </div>
    </section>

    <section class="box" aria-labelledby="ss-findings">
      <header class="box-header head">
        <h3 id="ss-findings" class="h">Findings</h3>
        <div class="btn-group" role="group" aria-label="Show">
          <button type="button" class="btn btn-small" :aria-pressed="filter === 'attention'" @click="filter = 'attention'">
            Need attention <span v-if="counts.attention" class="counter">{{ counts.attention }}</span>
          </button>
          <button type="button" class="btn btn-small" :aria-pressed="filter === 'closed'" @click="filter = 'closed'">Closed</button>
          <button type="button" class="btn btn-small" :aria-pressed="filter === ''" @click="filter = ''">All</button>
        </div>
      </header>
      <ErrorState v-if="findings.error" :error="findings.error" />
      <Loading v-else-if="!findings.data" />
      <p v-else-if="!shown.length" class="box-empty">
        {{ filter === "attention" ? "Nothing needs attention." : filter === "closed" ? "No closed findings." : "Nothing found yet." }}
        <template v-if="filter === 'attention' && counts.blocked">
          <br /><span class="small secondary">{{ counts.blocked }} {{ counts.blocked === 1 ? "push was" : "pushes were" }} refused, so nothing got in.</span>
        </template>
      </p>
      <ul v-else class="list">
        <li v-for="f in shown" :key="f.id" class="box-row row">
          <Icon :name="open(f) ? 'alert' : f.state === 'blocked' ? 'shield' : 'check'" :class="open(f) ? 'text-attention' : 'muted'" />
          <div class="grow">
            <p>
              <strong>{{ categoryWords[f.category] }}</strong> <span class="mono small">{{ f.rule }}</span>
              <span class="tag tag-outline">{{ stateWords[f.state] }}</span>
            </p>
            <p class="small"><span class="mono">{{ f.path }}:{{ f.line }}</span><template v-if="f.commit"> in <span class="mono">{{ f.commit.slice(0, 7) }}</span></template></p>
            <p class="small secondary">
              <template v-if="f.state === 'blocked'">Refused</template><template v-else-if="f.state === 'bypassed'">Pushed past protection</template><template v-else>Found</template>
              <RelTime :at="f.created_at" /><template v-if="f.pusher"> · pushed by {{ f.pusher }}</template><template v-if="f.bypass_reason"> as {{ bypassWords[f.bypass_reason] ?? f.bypass_reason }}</template>
            </p>
            <p v-if="open(f) && f.category !== 'pii' && f.category !== 'export_marker'" class="small text-attention">
              It's in the history: revoke or rotate the credential, then close this.
            </p>
            <form v-if="closing === f.id" class="close" :aria-label="`Close finding ${f.id}`" @submit.prevent="close(f.id)">
              <select v-model="closeAs" class="input" aria-label="How it was closed">
                <option v-for="(w, k) in closeWords" :key="k" :value="k">{{ w }}</option>
              </select>
              <button type="submit" class="btn btn-small btn-primary" :disabled="busy">Close</button>
              <button type="button" class="btn btn-small" @click="closing = 0">Cancel</button>
            </form>
          </div>
          <button v-if="open(f) && can('repo.secretalerts.write') && closing !== f.id" type="button" class="btn btn-small" @click="(closing = f.id), (closeAs = 'revoked')">
            Close…
          </button>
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

.intro,
.err {
  margin: 0;
}

.head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-3);
}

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

.stack-sm p {
  margin: 0;
}

.levels {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  margin: 0;
  padding: 0;
  border: 0;
}

.level {
  display: flex;
  align-items: flex-start;
  gap: var(--space-2);
}

.level > span {
  display: flex;
  flex-direction: column;
}

.approval p {
  margin: 0 0 var(--space-2);
}

.cmd {
  margin: 0;
  padding: var(--space-2) var(--space-3);
  border: var(--border-width) solid var(--color-border-subtle);
  border-radius: var(--radius-default);
  overflow-x: auto;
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

.close {
  display: flex;
  gap: var(--space-2);
  margin-top: var(--space-2);
}
</style>
