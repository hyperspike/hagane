<script setup lang="ts">
// A piece of evidence, beside the page or full screen: a version of it
// (the latest, or one picked), who wrote each version and from what (the
// run and job, the agent task, from Hagane's records), the commit it is
// about and whether that is still the head, its signature's state, and a
// diff between two Markdown versions. Its creator, or one who triages,
// publishes a new version, restores an old one, or deletes it. HTML is
// shown only in a frame sandboxed with no allow- tokens at all, from the
// version's own URL, never in this page (decision 10). Escape closes it.
import { computed, nextTick, onMounted, reactive, ref, watch } from "vue";
import type { IssueArtifact, IssueArtifactVersion } from "@/api/types";
import Byline from "@/components/Byline.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import MarkdownInput from "@/components/MarkdownInput.vue";
import RelTime from "@/components/RelTime.vue";
import SafeHtml from "@/components/SafeHtml.vue";
import { commitState, contentURL, isMarkdownType, planProgress, provenanceParts, SIGNATURE_WORDS, signatureShown, TYPE_ICONS, typeLabel } from "@/lib/evidence";
import { deleteEvidence, describeEvidence, getEvidence, getVersion, publishVersion, restoreVersion, type At } from "@/lib/evidenceCalls";
import { bytes, plural, shortSha } from "@/lib/format";
import { agentTaskLink, commitLink, runLink } from "@/lib/links";
import { ApiError, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import EvidenceDiff from "./EvidenceDiff.vue";

const props = defineProps<{ at: At; pull: boolean; number: number }>();
const emit = defineEmits<{ close: []; changed: [] }>();

// Read again after each write (round).
const round = ref(0);
const detail = useLoad(
  () => `${props.at.owner}/${props.at.repo}#${props.at.number}/${props.number}@${round.value}`,
  () => getEvidence(props.at, props.pull, props.number),
);
const a = computed(() => detail.data?.artifact);
const versions = computed(() => detail.data?.versions ?? []);
// The version shown: the latest unless one is picked.
const picked = ref(0);
const shown = computed(() => picked.value || a.value?.version || 0);
const version = useLoad(
  () => (a.value && shown.value ? `${a.value.id}@${shown.value}#${round.value}` : ""),
  () => (a.value && shown.value ? getVersion(props.at, props.pull, props.number, shown.value) : Promise.resolve(undefined)),
);
const v = computed(() => version.data);
const markdown = computed(() => !!a.value && isMarkdownType(a.value.type));
const plan = computed(() => (a.value?.type === "plan" && v.value?.body ? planProgress(v.value.body) : undefined));
const content = computed(() => (a.value && v.value ? contentURL(props.at, props.at.number, props.pull, a.value.number, v.value.version) : ""));
const link = computed(() => (v.value?.url && /^https?:\/\//i.test(v.value.url) ? v.value.url : ""));

// A diff of the shown version against another Markdown one.
const against = ref(0);
watch(shown, () => (against.value = 0));

const full = ref(false);
const head = ref<HTMLElement>();
onMounted(() => void nextTick(() => head.value?.focus()));

// Writes.
const busy = ref(false);
const error = ref("");
const note = ref("");
async function act(f: () => Promise<IssueArtifact | void>, after?: (x: IssueArtifact | void) => void) {
  busy.value = true;
  error.value = "";
  note.value = "";
  try {
    const x = await f();
    after?.(x);
    picked.value = 0;
    round.value++;
    emit("changed");
  } catch (e) {
    if (e instanceof ApiError && e.status === 412) {
      error.value = "Someone published a newer version since this was opened. It's shown now: publish again over it if you mean to.";
      picked.value = 0;
      round.value++;
    } else error.value = failure(e);
  } finally {
    busy.value = false;
  }
}

const publishing = reactive({ open: false, body: "", url: "", commit_oid: "" });
function openPublish() {
  publishing.open = true;
  publishing.body = a.value?.body ?? "";
  publishing.url = a.value?.url ?? "";
  publishing.commit_oid = "";
}
const publish = () =>
  act(
    () => publishVersion(props.at, props.pull, a.value!, publishing),
    () => (publishing.open = false),
  );
const restore = (n: number) => act(() => restoreVersion(props.at, props.pull, props.number, n));

const describing = reactive({ open: false, text: "" });
const describe = () =>
  act(
    () => describeEvidence(props.at, props.pull, props.number, describing.text),
    () => (describing.open = false),
  );

const sure = ref(false);
async function remove() {
  busy.value = true;
  error.value = "";
  try {
    await deleteEvidence(props.at, props.pull, props.number);
    emit("changed");
    emit("close");
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const sig = (s: IssueArtifactVersion["signature"]) => SIGNATURE_WORDS[signatureShown(s)];
const sigClass = (s: IssueArtifactVersion["signature"]) => `sig-${signatureShown(s)}`;
</script>

<template>
  <aside class="panel" :class="{ full }" role="dialog" aria-labelledby="ev-head" @keydown.escape="emit('close')">
    <header class="panel-head">
      <Icon v-if="a" :name="TYPE_ICONS[a.type]" class="muted" :label="typeLabel(a.type)" />
      <h2 id="ev-head" ref="head" class="h" tabindex="-1">{{ a?.name ?? "Evidence" }}</h2>
      <button type="button" class="btn btn-small" :aria-pressed="full" @click="full = !full">{{ full ? "Beside the page" : "Full screen" }}</button>
      <button type="button" class="btn btn-small icon-btn" aria-label="Close the evidence" @click="emit('close')"><Icon name="x" /></button>
    </header>

    <ErrorState v-if="detail.error" :error="detail.error" />
    <Loading v-else-if="!a" />
    <template v-else>
      <p v-if="error" class="text-danger small" role="alert">{{ error }}</p>

      <section class="summary small" aria-label="About it">
        <p class="meta">
          {{ typeLabel(a.type) }} · {{ plural(detail.data!.total_count, "version") }} · added by <Byline :who="a.creator" />&nbsp;<RelTime :at="a.created_at" />
        </p>
        <p v-if="!describing.open && a.description" class="desc">{{ a.description }}</p>
        <form v-if="describing.open" class="field-row" @submit.prevent="describe">
          <label for="ev-desc" class="sr-only">Description</label>
          <input id="ev-desc" v-model="describing.text" class="input input-small grow" maxlength="1000" autocomplete="off" />
          <button type="submit" class="btn btn-small" :disabled="busy">Save</button>
          <button type="button" class="btn btn-small" @click="describing.open = false">Cancel</button>
        </form>
      </section>

      <div v-if="a.viewer_can.publish" class="actions">
        <button type="button" class="btn btn-small" :disabled="busy" :aria-expanded="publishing.open" @click="publishing.open ? (publishing.open = false) : openPublish()">
          <Icon name="plus" />Publish a new version
        </button>
        <button v-if="!describing.open" type="button" class="btn btn-small" :disabled="busy" @click="((describing.open = true), (describing.text = a.description))"><Icon name="pencil" />Description</button>
        <template v-if="a.viewer_can.delete">
          <button v-if="!sure" type="button" class="btn btn-small text-danger" :disabled="busy" @click="sure = true"><Icon name="trash" />Delete</button>
          <span v-else class="field-row small">
            It and its {{ plural(detail.data!.total_count, "version") }} are hidden now, and kept for the audit window.
            <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="remove">Delete</button>
            <button type="button" class="btn btn-small" @click="sure = false">Keep it</button>
          </span>
        </template>
      </div>

      <form v-if="publishing.open" class="publish stack" @submit.prevent="publish">
        <h3 class="h-sub">Version {{ a.version + 1 }}</h3>
        <div v-if="a.type === 'link'" class="field">
          <label for="ev-url">URL</label>
          <input id="ev-url" v-model="publishing.url" class="input" type="url" maxlength="2000" required autocomplete="off" spellcheck="false" />
        </div>
        <div v-else-if="markdown" class="field">
          <label for="ev-body">Body</label>
          <MarkdownInput id="ev-body" v-model="publishing.body" rows="10" />
        </div>
        <div v-else class="field">
          <label for="ev-page">HTML</label>
          <textarea id="ev-page" v-model="publishing.body" class="input mono" rows="10" spellcheck="false" />
        </div>
        <div class="field">
          <label for="ev-commit">Commit <span class="muted">(optional)</span></label>
          <input id="ev-commit" v-model="publishing.commit_oid" class="input mono" maxlength="64" :placeholder="pull ? 'The head' : 'None'" autocomplete="off" spellcheck="false" />
        </div>
        <div class="form-actions">
          <button type="submit" class="btn btn-primary btn-small" :disabled="busy || (a.type === 'link' ? !publishing.url.trim() : !publishing.body.trim())">Publish</button>
          <button type="button" class="btn btn-small" @click="publishing.open = false">Cancel</button>
        </div>
      </form>

      <section class="version" aria-labelledby="ev-version">
        <header class="version-head small">
          <h3 id="ev-version" class="h-sub">Version {{ shown }}<template v-if="shown === a.version"> (latest)</template></h3>
          <template v-if="v">
            <template v-if="v.commit_oid">
              <RouterLink :to="commitLink(at, v.commit_oid)" class="sha" :title="`About ${v.commit_oid}`">{{ shortSha(v.commit_oid) }}</RouterLink>
              <span v-if="v.outdated" class="tag tag-outline" title="This commit is no longer the head of the pull request">Outdated</span>
              <span v-else-if="pull" class="tag tag-outline" title="The pull request's head">Head</span>
            </template>
            <span class="tag tag-outline" :class="sigClass(v.signature)" :title="v.signature.error || undefined"><Icon :name="signatureShown(v.signature) === 'signed' ? 'shield-lock' : 'shield'" :size="12" />{{ sig(v.signature) }}</span>
            <span v-if="plan?.total" class="secondary">{{ plan.done }} of {{ plan.total }} done</span>
          </template>
        </header>
        <ErrorState v-if="version.error" :error="version.error" />
        <Loading v-else-if="!v" />
        <template v-else>
          <p class="small secondary who">
            Written by <Byline :who="v.actor" /><template v-if="v.on_behalf_of">&nbsp;for <Byline :who="v.on_behalf_of" /></template>
            <template v-if="provenanceParts(v).run"
              >&nbsp;in <RouterLink :to="runLink(at, provenanceParts(v).run!)">run #{{ provenanceParts(v).run }}</RouterLink></template
            ><template v-if="provenanceParts(v).job">, job <span class="mono">{{ provenanceParts(v).job }}</span></template
            ><template v-if="provenanceParts(v).task"
              >&nbsp;in <RouterLink :to="agentTaskLink(at, provenanceParts(v).task!)">agent task #{{ provenanceParts(v).task }}</RouterLink></template
            >
            <span v-if="v.provenance.agent" class="tag tag-outline">Agent</span>
            <RelTime :at="v.created_at" />
            <template v-if="v.restored_from"> · restores version {{ v.restored_from }}</template>
          </p>
          <p v-if="v.hidden_from_agents" class="small muted">This version is hidden from agents on this repository.</p>
          <div v-else-if="markdown" class="body">
            <SafeHtml v-if="v.body_html" :html="v.body_html" />
            <pre v-else class="raw">{{ v.body }}</pre>
          </div>
          <div v-else-if="a.type === 'embedded_html'" class="body html">
            <!-- No allow- tokens: no scripts, forms, popups or navigation, and an opaque origin. -->
            <iframe :key="content" :src="content" sandbox="" referrerpolicy="no-referrer" loading="lazy" :title="`${a.name}, version ${v.version}`" class="html-frame" />
            <p class="small muted">
              Shown sandboxed: its scripts don't run and it loads nothing. <a :href="content" download>Download it</a> ({{ bytes(v.size) }}).
            </p>
          </div>
          <p v-else-if="link" class="body">
            <a :href="link" target="_blank" rel="noopener noreferrer nofollow" class="link-out"><Icon name="link" />{{ link }}</a>
          </p>
          <p v-if="v.sha256" class="small muted mono digest" title="The body's SHA-256">sha256:{{ v.sha256 }}</p>
        </template>
      </section>

      <EvidenceDiff v-if="markdown && against && v" :at="at" :pull="pull" :number="number" :a="Math.min(against, shown)" :b="Math.max(against, shown)" @close="against = 0" />

      <section class="versions" aria-labelledby="ev-versions">
        <h3 id="ev-versions" class="h-sub">Versions</h3>
        <ol class="list">
          <li v-for="x in versions" :key="x.version" :class="{ on: x.version === shown }">
            <button type="button" class="link-button strong" :aria-pressed="x.version === shown" @click="picked = x.version">Version {{ x.version }}</button>
            <span class="small secondary row">
              <Byline :who="x.actor" />
              <template v-if="x.provenance.run">· run #{{ x.provenance.run }}</template>
              <template v-if="x.provenance.agent_task">· task #{{ x.provenance.agent_task }}</template>
              <template v-if="x.restored_from">· restores {{ x.restored_from }}</template>
              <RelTime :at="x.created_at" />
            </span>
            <span class="row small">
              <span v-if="x.commit_oid" class="mono muted">{{ shortSha(x.commit_oid) }}</span>
              <span v-if="x.outdated" class="tag tag-outline">Outdated</span>
              <span class="muted" :class="sigClass(x.signature)">{{ sig(x.signature) }}</span>
              <span class="spacer" />
              <button v-if="markdown && x.version !== shown && !x.hidden_from_agents" type="button" class="btn btn-small" :aria-pressed="against === x.version" @click="against = against === x.version ? 0 : x.version">
                <Icon name="diff" />Compare
              </button>
              <button v-if="a.viewer_can.publish && x.version !== a.version && !x.hidden_from_agents" type="button" class="btn btn-small" :disabled="busy" @click="restore(x.version)">
                <Icon name="history" />Restore
              </button>
            </span>
          </li>
        </ol>
        <p v-if="detail.data!.has_next_page" class="small muted">Older versions aren't listed here; hags issue evidence view lists them all.</p>
      </section>
    </template>
  </aside>
</template>

<style scoped>
.panel {
  position: fixed;
  top: var(--layout-header-height);
  right: 0;
  bottom: 0;
  z-index: 20;
  width: min(720px, 100vw);
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  padding: var(--space-4);
  overflow-y: auto;
  border-left: var(--border-width) solid var(--color-border-default);
  background: var(--color-surface-page);
  box-shadow: var(--shadow-overlay, 0 8px 24px rgb(0 0 0 / 20%));
}

.panel.full {
  left: 0;
  width: auto;
  border-left: 0;
}

.panel-head {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.h {
  flex: 1;
  margin: 0;
  font-size: var(--font-size-base);
  overflow-wrap: anywhere;
}

.h:focus {
  outline: none;
}

.h-sub {
  margin: 0;
  font-size: var(--font-size-ui-sm);
  font-weight: var(--font-weight-semibold);
}

.summary p,
.who {
  margin: 0;
}

.meta,
.who,
.version-head,
.row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-1) var(--space-2);
}

.desc {
  margin-top: var(--space-1) !important;
  white-space: pre-wrap;
}

.actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

.publish {
  padding: var(--space-3);
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
}

.version {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  padding: var(--space-3);
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
}

.body {
  min-width: 0;
}

.raw {
  margin: 0;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}

.html-frame {
  display: block;
  width: 100%;
  height: 60vh;
  border: var(--border-width) solid var(--color-border-subtle);
  border-radius: var(--radius-default);
  background: #fff; /* a page is drawn on white, as a browser draws it */
}

.full .html-frame {
  height: calc(100vh - 16rem);
}

.link-out {
  display: inline-flex;
  align-items: center;
  gap: var(--space-1);
  overflow-wrap: anywhere;
}

.digest {
  margin: 0;
  overflow-wrap: anywhere;
}

.sig-signed {
  color: var(--color-success-text);
}

.sig-failed,
.sig-unverified {
  color: var(--color-danger-text);
}

.versions {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.list li {
  display: flex;
  flex-direction: column;
  gap: 2px;
  padding: var(--space-2);
  border-top: var(--border-width) solid var(--color-border-subtle);
}

.list li.on {
  background: var(--color-surface-inset);
}

.spacer {
  flex: 1;
}

.grow {
  flex: 1;
  min-width: 0;
}

.input-small {
  height: var(--control-height-small);
  padding: 0 8px;
}

.icon-btn {
  padding: 0 6px;
}

.link-button {
  align-self: flex-start;
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-text-link);
  font: inherit;
  cursor: pointer;
}
</style>
