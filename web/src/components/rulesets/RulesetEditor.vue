<script setup lang="ts">
// One ruleset, a repo's or an org's, or a new one: its name and whether
// it's on; which branches or tags (and, for an org, which repos); which
// rules, with their settings; who may bypass it; and deleting it.
import { computed, reactive, ref, watch } from "vue";
import { useRouter } from "vue-router";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { PATTERN_RULES, RULES, TIER_DEFAULTS, TIER_FIGURES, blankForm, fromForm, toForm, type PatternRule, type RulesetForm } from "@/lib/rulesets";
import type { RulesetScope } from "@/lib/rulesetScope";

const props = defineProps<{ scope: RulesetScope; scopeKey: string; id: string; canWrite: boolean }>();
const router = useRouter();
const rs = useLoad(() => `${props.scopeKey}#${props.id}`, () => (props.id ? props.scope.get(props.id) : Promise.resolve(undefined)));
const form = reactive<RulesetForm>(blankForm(props.scope.org));
watch(() => rs.data, (r) => r && Object.assign(form, toForm(r)), { immediate: true });

const enforcements = [
  { value: "active", label: "Active", help: "Its rules are enforced." },
  { value: "evaluate", label: "Evaluate", help: "Nothing is refused; what would have been is recorded in the audit log, to try a policy first." },
  { value: "disabled", label: "Off", help: "It does nothing." },
] as const;
const none = computed(() => !RULES.some((r) => form.rules[r.type]));
const isPattern = (t: string): t is PatternRule => (PATTERN_RULES as readonly string[]).includes(t);
const pattern = (t: string) => form.patterns[t as PatternRule];
const busy = ref(false);
const error = ref("");
const saved = ref(false);
async function save() {
  busy.value = true;
  error.value = "";
  saved.value = false;
  try {
    const body = fromForm(form, props.scope.org);
    if (props.id) {
      rs.data = await props.scope.update(props.id, body);
      saved.value = true;
    } else {
      const r = await props.scope.create(body);
      await router.replace(props.scope.link(r.id));
    }
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const deleting = ref(false);
async function remove() {
  busy.value = true;
  error.value = "";
  try {
    await props.scope.remove(props.id);
    await router.push(props.scope.listLink);
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const addBypass = () => form.bypass.push({ kind: "team", name: "" });
const bypassHelp = { user: "A user or bot, by login", team: "A team of the repository's organization, by slug", role: "Anyone holding a repo role, by name" };
</script>

<template>
  <div class="stack">
    <p><RouterLink :to="scope.listLink" class="small"><Icon name="arrow-left" :size="12" /> Rulesets</RouterLink></p>
    <ErrorState v-if="rs.error" :error="rs.error" />
    <Loading v-else-if="id && !rs.data" />
    <form v-else class="stack" @submit.prevent="save">
      <fieldset class="plain stack" :disabled="!canWrite || busy">
        <section class="box" aria-labelledby="re-h">
          <h2 id="re-h" class="box-header h">{{ id ? "Ruleset" : "New ruleset" }}</h2>
          <div class="pad stack-sm">
            <div class="field">
              <label for="re-name">Name</label>
              <input id="re-name" v-model="form.name" class="input" required maxlength="100" />
            </div>
            <div class="field">
              <span class="label">Enforcement</span>
              <label v-for="e in enforcements" :key="e.value" class="choice">
                <input v-model="form.enforcement" type="radio" name="re-enf" :value="e.value" />
                <span>{{ e.label }} <span class="help small secondary">{{ e.help }}</span></span>
              </label>
            </div>
          </div>
        </section>

        <section class="box" aria-labelledby="re-t-h">
          <h2 id="re-t-h" class="box-header h">Applies to</h2>
          <div class="pad stack-sm">
            <div class="field">
              <label for="re-target">Refs</label>
              <select id="re-target" v-model="form.target" class="input narrow">
                <option value="branch">Branches</option>
                <option value="tag">Tags</option>
              </select>
            </div>
            <div class="two">
              <div class="field">
                <label for="re-inc">Include</label>
                <textarea id="re-inc" v-model="form.refInclude" class="input mono" rows="3" spellcheck="false" />
              </div>
              <div class="field">
                <label for="re-exc">Exclude <span class="muted">(optional)</span></label>
                <textarea id="re-exc" v-model="form.refExclude" class="input mono" rows="3" spellcheck="false" />
              </div>
            </div>
            <p class="help small secondary">
              One pattern a line. <span class="mono">*</span> matches within a path segment, <span class="mono">**</span> across them;
              <span class="mono">~DEFAULT_BRANCH</span> is the default branch, <span class="mono">~ALL</span> everything.
            </p>
            <template v-if="scope.org">
              <div class="two">
                <div class="field">
                  <label for="re-rinc">Repositories</label>
                  <textarea id="re-rinc" v-model="form.repoInclude" class="input mono" rows="3" spellcheck="false" />
                </div>
                <div class="field">
                  <label for="re-rexc">Except <span class="muted">(optional)</span></label>
                  <textarea id="re-rexc" v-model="form.repoExclude" class="input mono" rows="3" spellcheck="false" />
                </div>
              </div>
              <p class="help small secondary">Repository names, one pattern a line; <span class="mono">*</span> is every repository.</p>
              <p v-if="form.repoProperty" class="small">
                Also only repositories whose custom properties match
                <span class="mono">{{ (form.repoProperty.include ?? []).map((t) => `${t.name}=${t.values.join("|")}`).join(", ") || "—" }}</span>
                <template v-if="form.repoProperty.exclude?.length">, except <span class="mono">{{ form.repoProperty.exclude.map((t) => `${t.name}=${t.values.join("|")}`).join(", ") }}</span></template>.
                <span class="secondary">Kept as it is.</span>
              </p>
            </template>
          </div>
        </section>

        <section class="box" aria-labelledby="re-r-h">
          <h2 id="re-r-h" class="box-header h">Rules</h2>
          <ul class="list">
            <li v-for="r in RULES" :key="r.type" class="box-row rule">
              <label class="choice">
                <input v-model="form.rules[r.type]" type="checkbox" />
                <span>{{ r.label }} <span class="help small secondary">{{ r.help }}</span></span>
              </label>
              <div v-if="r.type === 'pull_request' && form.rules.pull_request" class="params stack-sm">
                <div class="field">
                  <label for="re-appr">Approvals needed</label>
                  <input id="re-appr" v-model.number="form.approvals" type="number" min="0" max="10" class="input narrow" />
                </div>
                <label class="choice"><input v-model="form.dismissStale" type="checkbox" /><span>Count only approvals of the head as it is now</span></label>
                <label class="choice"
                  ><input v-model="form.lastPush" type="checkbox" /><span>Don't count the approval of whoever pushed the head (the most recent push)</span></label
                >
                <label class="choice"><input v-model="form.codeOwners" type="checkbox" /><span>Require approval from code owners</span></label>
                <label class="choice"><input v-model="form.threads" type="checkbox" /><span>Require every line-comment thread resolved</span></label>
              </div>
              <div v-if="r.type === 'required_status_checks' && form.rules.required_status_checks" class="params stack-sm">
                <div class="field">
                  <label for="re-checks">Checks</label>
                  <textarea id="re-checks" v-model="form.checks" class="input mono" rows="3" spellcheck="false" placeholder="ci/build" />
                  <p class="help small secondary">Status contexts, one a line.</p>
                </div>
                <label class="choice"><input v-model="form.strict" type="checkbox" /><span>Require the branch to be up to date <span class="help small secondary">so the checks ran on what will merge</span></span></label>
              </div>
              <div v-if="r.type === 'merge_queue' && form.rules.merge_queue" class="params two three">
                <div class="field">
                  <label for="re-qm">Merge by</label>
                  <select id="re-qm" v-model="form.queueMethod" class="input">
                    <option value="merge">Merge commit</option>
                    <option value="squash">Squash</option>
                    <option value="rebase">Rebase</option>
                  </select>
                </div>
                <div class="field">
                  <label for="re-qb">Batch size</label>
                  <input id="re-qb" v-model.number="form.queueBatch" type="number" min="1" max="100" class="input" />
                </div>
                <div class="field">
                  <label for="re-qt">Checks time out after (minutes)</label>
                  <input id="re-qt" v-model.number="form.queueTimeout" type="number" min="1" max="360" class="input" />
                </div>
              </div>
              <div v-if="r.type === 'required_workflows' && form.rules.required_workflows" class="params stack-sm">
                <p class="small secondary">
                  Each runs from its own repository, pinned to a commit or tag, whatever this repository's files say. Its repository must be in this enterprise,
                  and readable by you.
                </p>
                <div v-for="(w, i) in form.required" :key="i" class="rw">
                  <div class="field">
                    <label :for="`re-rw-repo-${i}`">Repository</label>
                    <input :id="`re-rw-repo-${i}`" v-model="w.repository" class="input mono" placeholder="org/repo" autocomplete="off" spellcheck="false" />
                  </div>
                  <div class="field">
                    <label :for="`re-rw-path-${i}`">Workflow file</label>
                    <input :id="`re-rw-path-${i}`" v-model="w.path" class="input mono" autocomplete="off" spellcheck="false" />
                  </div>
                  <div class="field">
                    <label :for="`re-rw-ref-${i}`">Commit or tag</label>
                    <input :id="`re-rw-ref-${i}`" v-model="w.ref" class="input mono" placeholder="v1.2 or a full sha" autocomplete="off" spellcheck="false" />
                  </div>
                  <button v-if="form.required.length > 1" type="button" class="btn btn-small rw-x" :aria-label="`Remove required workflow ${i + 1}`" @click="form.required.splice(i, 1)">
                    Remove
                  </button>
                </div>
                <p class="help small secondary">Never a branch, so what runs changes only when this rule does. A tag can still be moved by whoever may write its repository's tags.</p>
                <p v-if="form.required.length < 10">
                  <button type="button" class="btn btn-small" @click="form.required.push({ repository: '', path: '.github/workflows/', ref: '' })">Add a workflow</button>
                </p>
              </div>
              <div v-if="r.type === 'required_evidence' && form.rules.required_evidence" class="params stack-sm">
                <p class="small secondary">
                  Each piece by its name on the pull request's Evidence tab. Only its latest version counts: it must name the head, be written by one of its
                  writers from this repository (never a fork's job, or someone with no part in the repository), and, if it must be signed, verify. The
                  reviewer agent publishes its findings as <span class="mono">Agent review</span>, signed.
                </p>
                <div v-for="(e, i) in form.evidence" :key="i" class="ev">
                  <div class="field">
                    <label :for="`re-ev-name-${i}`">Evidence</label>
                    <input :id="`re-ev-name-${i}`" v-model="e.name" class="input" placeholder="Agent review" maxlength="231" autocomplete="off" />
                  </div>
                  <div class="field">
                    <label :for="`re-ev-w-${i}`">Writers</label>
                    <textarea :id="`re-ev-w-${i}`" v-model="e.writers" class="input mono" rows="2" placeholder="agent:reviewer&#10;team:qa" spellcheck="false" :aria-describedby="`re-ev-wh-${i}`" />
                    <p :id="`re-ev-wh-${i}`" class="help small secondary">One a line: <span class="mono">user:</span>, <span class="mono">team:</span>, <span class="mono">bot:</span> or <span class="mono">agent:</span> and a login or slug. A job writes as the enterprise's Actions bot.</p>
                  </div>
                  <label class="choice"><input v-model="e.signed" type="checkbox" /> Signed</label>
                  <button v-if="form.evidence.length > 1" type="button" class="btn btn-small rw-x" :aria-label="`Remove required evidence ${i + 1}`" @click="form.evidence.splice(i, 1)">
                    Remove
                  </button>
                </div>
                <p v-if="form.evidence.length < 20">
                  <button type="button" class="btn btn-small" @click="form.evidence.push({ name: '', writers: '', signed: false })">Add evidence</button>
                </p>
              </div>
              <div v-if="r.type === 'review_tier' && form.rules.review_tier" class="params stack-sm">
                <p class="small secondary">
                  A pull request's tier is the highest its changed paths match, or higher when the code graph finds it reaches widely: many dependents, several
                  parts of the code, or deleted tests.
                </p>
                <div class="two">
                  <div class="field">
                    <label for="re-th">High-tier paths</label>
                    <textarea id="re-th" v-model="form.tierHigh" class="input mono" rows="3" spellcheck="false" placeholder="internal/auth/**" />
                  </div>
                  <div class="field">
                    <label for="re-tm">Medium-tier paths</label>
                    <textarea id="re-tm" v-model="form.tierMedium" class="input mono" rows="3" spellcheck="false" placeholder="web/**" />
                  </div>
                </div>
                <p class="help small secondary">Globs, one a line: * within a directory, ** across. A path matching both is high.</p>
                <div class="two">
                  <div class="field">
                    <label for="re-tam">Approvals at medium</label>
                    <input id="re-tam" v-model.number="form.tierApprovalsMedium" type="number" min="0" max="10" class="input narrow" />
                  </div>
                  <div class="field">
                    <label for="re-tah">Approvals at high</label>
                    <input id="re-tah" v-model.number="form.tierApprovalsHigh" type="number" min="0" max="10" class="input narrow" />
                  </div>
                </div>
                <p class="help small secondary">
                  These raise a pull request rule's approvals, never lower them; a low-tier pull request needs only the pull request rule's.
                </p>
                <fieldset v-for="t in (['high', 'medium'] as const)" :key="t" class="plain stack-xs">
                  <legend class="label">{{ t === "high" ? "High" : "Medium" }} when the code graph finds at least</legend>
                  <div class="two three">
                    <div v-for="x in TIER_FIGURES" :key="x.figure" class="field">
                      <label :for="`re-tt-${t}-${x.figure}`">{{ x.label }}</label>
                      <input
                        :id="`re-tt-${t}-${x.figure}`"
                        v-model.number="form.tierThresholds[t][x.figure]"
                        type="number"
                        min="1"
                        :max="x.max"
                        class="input narrow"
                        :placeholder="String(TIER_DEFAULTS[t][x.figure])"
                      />
                    </div>
                  </div>
                </fieldset>
                <p class="help small secondary">
                  Empty is the default, shown faded. Where several rulesets set one, the lowest wins, and a ruleset that leaves one empty counts as its default.
                  Dependent files count up to 20.
                </p>
              </div>
              <div v-if="r.type === 'max_file_size' && form.rules.max_file_size" class="params">
                <div class="field">
                  <label for="re-mfs">Largest file (MiB)</label>
                  <input id="re-mfs" v-model.number="form.maxFileSize" type="number" min="1" max="1024" class="input narrow" />
                </div>
              </div>
              <div v-if="r.type === 'file_path_restriction' && form.rules.file_path_restriction" class="params">
                <div class="field">
                  <label for="re-rp">Paths</label>
                  <textarea id="re-rp" v-model="form.restrictedPaths" class="input mono" rows="3" spellcheck="false" placeholder="secrets/**" />
                  <p class="help small secondary">Globs, one a line: * within a directory, ** across.</p>
                </div>
              </div>
              <div v-if="r.type === 'file_extension_restriction' && form.rules.file_extension_restriction" class="params">
                <div class="field">
                  <label for="re-rx">Extensions</label>
                  <textarea id="re-rx" v-model="form.restrictedExtensions" class="input mono" rows="3" spellcheck="false" placeholder=".exe" />
                  <p class="help small secondary">One a line, such as .exe or .tar.gz; case doesn't matter.</p>
                </div>
              </div>
              <div v-if="r.type === 'max_file_path_length' && form.rules.max_file_path_length" class="params">
                <div class="field">
                  <label for="re-mpl">Longest path (bytes)</label>
                  <input id="re-mpl" v-model.number="form.maxPathLength" type="number" min="1" max="4096" class="input narrow" />
                </div>
              </div>
              <div v-if="isPattern(r.type) && form.rules[r.type]" class="params stack-sm">
                <div class="two">
                  <div class="field">
                    <label :for="`re-po-${r.type}`">Must</label>
                    <select :id="`re-po-${r.type}`" v-model="pattern(r.type).operator" class="input">
                      <option value="starts_with">Start with</option>
                      <option value="ends_with">End with</option>
                      <option value="contains">Contain</option>
                      <option value="regex">Match the regular expression</option>
                    </select>
                  </div>
                  <div class="field">
                    <label :for="`re-pp-${r.type}`">Pattern</label>
                    <input :id="`re-pp-${r.type}`" v-model="pattern(r.type).pattern" class="input mono" maxlength="1000" spellcheck="false" />
                  </div>
                </div>
                <label class="choice"><input v-model="pattern(r.type).negate" type="checkbox" /><span>Refuse what passes, instead of what doesn't</span></label>
                <div class="field">
                  <label :for="`re-pn-${r.type}`">Name <span class="secondary">(optional)</span></label>
                  <input :id="`re-pn-${r.type}`" v-model="pattern(r.type).name" class="input" maxlength="100" placeholder="A ticket number first" />
                  <p class="help small secondary">What a refused push is told, instead of the pattern.</p>
                </div>
              </div>
              <div v-if="r.type === 'workflow_lockfile' && form.rules.workflow_lockfile" class="params stack-sm">
                <div class="field">
                  <label for="re-lw">Workflows <span class="secondary">(optional)</span></label>
                  <textarea id="re-lw" v-model="form.lockfileWorkflows" class="input mono" rows="3" spellcheck="false" placeholder=".github/workflows/release.yml" />
                  <p class="help small secondary">
                    Globs of workflow paths, one a line: * within a directory, ** across. Empty is every workflow. A workflow the lockfile doesn't have fails
                    before any job starts, one with no actions too; in evaluate mode it runs, and the audit log says it would have failed.
                  </p>
                </div>
              </div>
              <div v-if="r.type === 'workflow_policy' && form.rules.workflow_policy" class="params stack-sm">
                <fieldset class="plain stack-xs">
                  <legend class="label">Agents' runs wait for approval</legend>
                  <label class="choice"><input v-model="form.agentApproval" type="radio" value="never" /><span>Never</span></label>
                  <label class="choice"><input v-model="form.agentApproval" type="radio" value="paths" /><span>When they change certain paths</span></label>
                  <label class="choice">
                    <input v-model="form.agentApproval" type="radio" value="tier" />
                    <span>Unless their pull request is low tier <span class="help small secondary">as a review tiers rule sets it; a push with no pull request waits</span></span>
                  </label>
                  <label class="choice"><input v-model="form.agentApproval" type="radio" value="always" /><span>Always</span></label>
                </fieldset>
                <div v-if="form.agentApproval === 'paths'" class="field">
                  <label for="re-ap">Paths</label>
                  <textarea id="re-ap" v-model="form.agentPaths" class="input mono" rows="3" spellcheck="false" placeholder=".github/**" />
                  <p class="help small secondary">Globs, one a line: * within a directory, ** across. A push whose changes aren't known, such as a new branch's first, waits too.</p>
                </div>
                <p class="help small secondary">
                  A ruleset only tightens. Whether agents' jobs may write or ask for OIDC tokens, and which fork pull requests' runs wait, is set in the
                  organization's Actions policy file, under its settings › Actions policy.
                </p>
              </div>
            </li>
          </ul>
        </section>

        <section class="box" aria-labelledby="re-b-h">
          <h2 id="re-b-h" class="box-header h">Bypass</h2>
          <div class="pad stack-sm">
            <p class="small secondary">Who the ruleset doesn't apply to. Agents never bypass.</p>
            <div v-for="(b, i) in form.bypass" :key="i" class="field-row">
              <label :for="`re-bk-${i}`" class="sr-only">Kind {{ i + 1 }}</label>
              <select :id="`re-bk-${i}`" v-model="b.kind" class="input">
                <option value="team">Team</option>
                <option value="user">User or bot</option>
                <option value="role">Repo role</option>
              </select>
              <label :for="`re-bn-${i}`" class="sr-only">Name {{ i + 1 }}</label>
              <input :id="`re-bn-${i}`" v-model="b.name" class="input mono grow" :placeholder="bypassHelp[b.kind]" autocomplete="off" spellcheck="false" />
              <button type="button" class="btn btn-small" :aria-label="`Remove bypass ${i + 1}`" @click="form.bypass.splice(i, 1)">Remove</button>
            </div>
            <p><button type="button" class="btn btn-small" @click="addBypass">Add bypass</button></p>
          </div>
        </section>
      </fieldset>

      <div v-if="canWrite" class="form-actions">
        <button type="submit" class="btn btn-primary" :disabled="busy || !form.name.trim() || none || !form.refInclude.trim()">
          {{ id ? "Save changes" : "Create ruleset" }}
        </button>
        <span v-if="none" class="small secondary">Choose at least one rule.</span>
        <span v-if="saved" class="small text-success" role="status">Saved.</span>
      </div>
      <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
    </form>

    <section v-if="id && rs.data && canWrite" class="box danger" aria-labelledby="re-d-h">
      <h2 id="re-d-h" class="box-header h">Delete this ruleset</h2>
      <div class="pad stack-sm">
        <p v-if="!deleting"><button type="button" class="btn" @click="deleting = true">Delete {{ rs.data.name }}…</button></p>
        <p v-else class="field-row">
          <button type="button" class="btn btn-danger" :disabled="busy" @click="remove">Delete ruleset</button>
          <button type="button" class="btn" @click="deleting = false">Cancel</button>
        </p>
      </div>
    </section>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.pad {
  padding: var(--space-4);
}

.plain {
  margin: 0;
  padding: 0;
  border: 0;
  min-width: 0;
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.stack-sm p {
  margin: 0;
}

.label {
  font-weight: var(--font-weight-semibold);
}

.two {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: var(--space-3);
}

.three {
  grid-template-columns: 1fr 1fr 1fr;
}

.narrow {
  max-width: 200px;
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.rule {
  flex-direction: column;
  align-items: stretch;
  gap: var(--space-2);
}

.choice {
  display: flex;
  align-items: baseline;
  gap: var(--space-2);
  font-weight: normal;
}

.params {
  margin-left: var(--space-5);
  padding-left: var(--space-3);
  border-left: 2px solid var(--color-border-subtle);
}

.grow {
  flex: 1;
  min-width: 0;
}

.danger {
  border-color: var(--color-danger-bg);
}

@media (max-width: 767.98px) {
  .two,
  .three {
    grid-template-columns: 1fr;
  }
}

.stack-xs {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
}

legend.label {
  margin-bottom: var(--space-1);
  padding: 0;
}

.rw {
  display: grid;
  grid-template-columns: minmax(0, 1fr) minmax(0, 1.4fr) minmax(0, 1fr) auto;
  gap: var(--space-2);
  align-items: end;
}

.rw-x {
  margin-bottom: 4px;
}

.ev {
  display: grid;
  grid-template-columns: minmax(0, 1fr) minmax(0, 1.4fr) auto auto;
  gap: var(--space-2);
  align-items: start;
}

@media (max-width: 767.98px) {
  .ev {
    grid-template-columns: 1fr;
  }
}
</style>
