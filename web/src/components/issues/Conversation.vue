<script setup lang="ts">
// The conversation of an issue or pull request: the opening post, the
// timeline, the composer, and the sidebar. A pull request adds through
// slots: #event for the kinds an issue has not (a review, a merge),
// #before-composer for the merge box, #sidebar-top for reviewers. An issue
// adds #after-body for its sub-issues and #sidebar-bottom, for issues like
// it.
import { computed, reactive, ref, watch } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import { call } from "@/lib/load";
import { useRepo } from "@/lib/repo";
import { done, failure } from "@/lib/mutate";
import type { HiddenReason } from "@/lib/moderation";
import type { IssueComment, TimelineItem } from "@/api/types";
import MarkdownInput from "@/components/MarkdownInput.vue";
import ChatPanel from "./ChatPanel.vue";
import FollowThread from "./FollowThread.vue";
import Avatar from "@/components/Avatar.vue";
import Byline from "@/components/Byline.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LabelChip from "@/components/LabelChip.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import type { IconName } from "@/icons.gen";
import { from, nameOf, same } from "@/lib/byline";
import { absoluteTime, plural, shortSha } from "@/lib/format";
import { evidenceHash } from "@/lib/evidence";
import { agentTaskLink, commitLink, issueLink, issuesLink, pullLink, type RepoRef } from "@/lib/links";
import { referrer, referrerLink, shortRef, splitName } from "@/lib/refs";
import { RELATION_KINDS, relationText } from "@/lib/relations";
import { session } from "@/lib/session";
import { formatMinutes } from "@/lib/duration";
import { num, str, type CloseReason, type LockReason, type Thread } from "@/lib/thread";
import CommentBox from "./CommentBox.vue";
import Confidentiality from "./Confidentiality.vue";
import IssuePlanning from "./IssuePlanning.vue";

const props = withDefaults(defineProps<{ t: Thread; repo: RepoRef; noun?: string; closable?: boolean }>(), { noun: "issue", closable: true });
const emit = defineEmits<{ deleted: [] }>();
defineSlots<{
  event?: (p: { item: TimelineItem }) => unknown;
  "after-body"?: () => unknown;
  "before-composer"?: () => unknown;
  "sidebar-top"?: () => unknown;
  "sidebar-bottom"?: () => unknown;
}>();

const i = computed(() => props.t.issue.data!);

// Edit history (D4): a body's earlier versions, and a comment's.
const { repo: repoData } = useRepo();
const canDropEdits = computed(() => !!repoData.data?.viewer_permissions?.includes("repo.issues.delete"));
const path = computed(() => ({ ...props.repo, number: i.value.number }));
const loadBodyEdits = async () => (await call(api.GET("/repos/{owner}/{repo}/issues/{number}/edits", { params: { path: path.value } }))).items;
const removeEdit = async (id: string) => {
  await call(api.DELETE("/repos/{owner}/{repo}/issues/{number}/edits/{edit_id}", { params: { path: { ...path.value, edit_id: id } } }));
};
const bodyEdited = ref<string>();
watch(
  () => [i.value.number, i.value.updated_at],
  async () => {
    try {
      bodyEdited.value = (await loadBodyEdits())[0]?.replaced_at;
    } catch {
      bodyEdited.value = undefined;
    }
  },
  { immediate: true },
);
const can = computed(() => i.value.viewer_can);
// Pinning (D4): triagers pin up to three open, non-confidential issues.
const pinnedHere = ref(false);
const pinError = ref("");
const pinnable = computed(() => !i.value.pull_request && !i.value.confidential && can.value.triage);
watch(
  () => [props.repo.owner, props.repo.repo, i.value.number, pinnable.value],
  async () => {
    if (!pinnable.value) return void (pinnedHere.value = false);
    try {
      const l = await call(api.GET("/repos/{owner}/{repo}/issues/pinned", { params: { path: props.repo } }));
      pinnedHere.value = l.items.some((x) => x.number === i.value.number);
    } catch {
      pinnedHere.value = false;
    }
  },
  { immediate: true },
);
async function togglePin() {
  pinError.value = "";
  try {
    const p = { params: { path: path.value } };
    const l = pinnedHere.value
      ? await call(api.DELETE("/repos/{owner}/{repo}/issues/{number}/pin", p))
      : await call(api.PUT("/repos/{owner}/{repo}/issues/{number}/pin", { ...p, body: {} }));
    pinnedHere.value = l.items.some((x) => x.number === i.value.number);
  } catch (e) {
    pinError.value = failure(e);
  }
}
// Transfer (D5): to another repository a triager also triages.
const router = useRouter();
const moving = reactive({ open: false, to: "", busy: false, error: "" });
async function transfer() {
  moving.busy = true;
  moving.error = "";
  try {
    const moved = await call(api.POST("/repos/{owner}/{repo}/issues/{number}/transfer", { params: { path: path.value }, body: { repository: moving.to.trim() } }));
    const [owner, repo] = moving.to.trim().split("/");
    await router.push(issueLink({ owner: owner!, repo: repo! }, moved.number));
  } catch (e) {
    moving.error = failure(e);
  } finally {
    moving.busy = false;
  }
}
const bodyHistory = computed(() => ({ load: loadBodyEdits, remove: canDropEdits.value ? removeEdit : undefined }));
const commentHistory = (id: string) => ({
  load: async () =>
    (await call(api.GET("/repos/{owner}/{repo}/issues/{number}/comments/{comment_id}/edits", { params: { path: { ...path.value, comment_id: id } } }))).items,
  remove: canDropEdits.value ? removeEdit : undefined,
});
const signedIn = computed(() => !!session.user);
// Abuse reports and hidden comments (00501): Report on what isn't yours;
// those who triage hide a comment, folding it away for everyone.
const name = computed(() => `${props.repo.owner}/${props.repo.repo}`);
const notMine = (a: { login?: string; on_behalf_of?: string | undefined }) => signedIn.value && a.login !== session.user?.login && a.on_behalf_of !== session.user?.login;
const issueReport = computed(() => (notMine(i.value.author) ? { kind: "issue" as const, repo: name.value, number: i.value.number } : undefined));
const commentReport = (x: IssueComment) => (notMine(x.author) ? { kind: "comment" as const, repo: name.value, number: i.value.number, comment_id: x.id } : undefined);
const hideComment = (x: IssueComment, reason: HiddenReason) =>
  props.t.act(() => done(api.PUT("/repos/{owner}/{repo}/issues/{number}/comments/{comment_id}/hidden", { params: { path: { ...path.value, comment_id: x.id } }, body: { reason } })));
const unhideComment = (x: IssueComment) =>
  props.t.act(() => done(api.DELETE("/repos/{owner}/{repo}/issues/{number}/comments/{comment_id}/hidden", { params: { path: { ...path.value, comment_id: x.id } } })));
// An agent task about this issue (00161): asked (or held), its pull request, and its end.
const AGENT_TASK_KINDS = ["agent_task_started", "agent_task_held", "agent_task_pull_opened", "agent_task_finished"];
// Evidence added or deleted (00710); a new version has no entry.
const EVIDENCE_KINDS = ["evidence_created", "evidence_deleted"];
const ISSUE_KINDS = new Set([...EVIDENCE_KINDS, "typed", "untyped", "field_changed", "comment", "closed", "reopened", "renamed", "labeled", "unlabeled", "assigned", "unassigned", "milestoned", "demilestoned", "locked", "unlocked", "made_confidential", "made_public", "referenced", "transferred", "estimated", "time_spent", "override_started", "override_ended", ...AGENT_TASK_KINDS, ...RELATION_KINDS]);

const draft = ref("");
// A confidential comment (00193): set when it is written, and it stays.
const secret = ref(false);
const closeAs = ref<CloseReason>("completed");
async function comment() {
  await props.t.comment(draft.value, secret.value);
  if (!props.t.error) {
    draft.value = "";
    secret.value = false;
  }
}
async function setState(s: "open" | "closed") {
  await props.t.setState(s, closeAs.value, draft.value, secret.value);
  if (!props.t.error) {
    draft.value = "";
    secret.value = false;
  }
}

const open = reactive({ labels: false, assignees: false, milestone: false });
async function openLabels() {
  open.labels = !open.labels;
  if (open.labels) await props.t.loadLabels();
}
async function openMilestones() {
  open.milestone = !open.milestone;
  if (open.milestone) await props.t.loadMilestones();
}
const hasLabel = (id: string) => i.value.labels.some((x) => x.id === id);
const assignee = ref("");
async function assign() {
  await props.t.assign(assignee.value.trim());
  if (!props.t.error) assignee.value = "";
}
const lockReason = ref<LockReason>("");
const confirmDelete = ref(false);
async function remove() {
  if (await props.t.remove()) emit("deleted");
}

const reasons: Record<string, string> = { completed: "as completed", not_planned: "as not planned", duplicate: "as a duplicate" };
const locks: Record<string, string> = { off_topic: "as off-topic", too_heated: "as too heated", resolved: "as resolved", spam: "as spam" };
const ICONS: Record<string, IconName> = {
  closed: "issue-closed",
  reopened: "issue-reopened",
  renamed: "pencil",
  transferred: "arrow-right",
  estimated: "clock",
  time_spent: "clock",
  labeled: "tag",
  unlabeled: "tag",
  assigned: "person",
  unassigned: "person",
  milestoned: "milestone",
  demilestoned: "milestone",
  locked: "lock",
  unlocked: "unlock",
  made_confidential: "eye-closed",
  made_public: "eye",
  referenced: "link",
  parent_added: "issue-tracked-by",
  parent_removed: "issue-tracked-by",
  sub_issue_added: "issue-tracks",
  sub_issue_removed: "issue-tracks",
  blocked_by_added: "blocked",
  blocked_by_removed: "blocked",
  blocking_added: "blocked",
  blocking_removed: "blocked",
  related_added: "link",
  related_removed: "link",
  typed: "issue-opened",
  untyped: "issue-opened",
  field_changed: "pencil",
  agent_task_started: "cpu",
  agent_task_held: "skip",
  agent_task_pull_opened: "git-pull-request",
  agent_task_finished: "cpu",
  override_started: "shield",
  override_ended: "shield",
  evidence_created: "beaker",
  evidence_deleted: "trash",
};
const taskNo = (t: TimelineItem) => Number(t.data?.task ?? 0);
const ended: Record<string, string> = { succeeded: "finished", failed: "failed", cancelled: "was cancelled on" };
const heldFor: Record<string, string> = { budget: "a monthly budget is spent", concurrency: "too many tasks are active" };
/** The other issue a relation entry names. */
const other = (t: TimelineItem) => (t.data?.issue ?? {}) as { repository?: string; number?: number; title?: string };
const label = (t: TimelineItem) => (t.data?.label ?? {}) as { name?: string; color?: string };
const c = (t: TimelineItem) => t.comment as IssueComment;
/** A typed entry's type name, at "type" or "from". */
const typeOf = (t: TimelineItem, k: string) => ((t.data as Record<string, { name?: string } | undefined> | undefined)?.[k]?.name ?? "");
/** A field change's new value as it reads ("" when cleared). */
const fieldTo = (t: TimelineItem) => {
  const v = (t.data as Record<string, unknown> | undefined)?.to;
  return v === null || v === undefined ? "" : typeof v === "object" ? String((v as { name?: string }).name ?? "") : String(v);
};
/** Who was assigned: someone here, or on the forge an issue came from. */
const whom = (t: TimelineItem) => str(t, "assignee") || str(t, "imported_assignee");
</script>

<template>
  <p v-if="t.error" class="text-danger alert" role="alert">{{ t.error }}</p>
  <div class="layout">
    <div class="stack main">
      <CommentBox
        id="issue-body"
        :author="i.author"
        :at="i.created_at"
        :edited="bodyEdited"
        :history="bodyHistory"
        :body="i.body"
        :html="i.body_html"
        :reactions="i.reactions"
        :can-edit="can.edit"
        :can-delete="false"
        :can-react="t.canReact"
        :report="issueReport"
        badge="Author"
        :busy="t.busy"
        @save="(b) => t.update({ body: b })"
        @react="t.reactIssue"
      />
      <slot name="after-body" />
      <ErrorState v-if="t.timeline.error" :error="t.timeline.error" />
      <Loading v-else-if="t.timeline.loading" />
      <template v-for="item in t.timeline.items" :key="item.id">
        <CommentBox
          v-if="item.kind === 'comment' && item.comment"
          :id="`comment-${c(item).id}`"
          :author="c(item).author"
          :at="c(item).created_at"
          :edited="c(item).edited_at"
          :history="commentHistory(c(item).id)"
          :body="c(item).body"
          :html="c(item).body_html"
          :reactions="c(item).reactions"
          :can-edit="c(item).viewer_can.edit"
          :can-delete="c(item).viewer_can.delete"
          :can-react="t.canReact"
          :badge="same(c(item).author, i.author) ? 'Author' : ''"
          :confidential="c(item).confidential"
          :report="commentReport(c(item))"
          :hidden="c(item).hidden"
          :can-hide="can.triage"
          :busy="t.busy"
          @save="(b) => t.editComment(c(item), b)"
          @remove="t.removeComment(c(item))"
          @react="(r, on) => t.reactComment(c(item), r, on)"
          @hide="(r) => hideComment(c(item), r)"
          @unhide="unhideComment(c(item))"
        />
        <div v-else-if="ISSUE_KINDS.has(item.kind)" class="event small secondary">
          <Icon :name="ICONS[item.kind] ?? 'dot-fill'" class="muted" />
          <Avatar v-if="item.actor" :name="nameOf(item.actor)" :src="item.actor.avatar_url" :size="16" />
          <Byline :who="item.actor" />{{ " " }}
          <template v-if="item.kind === 'closed'">closed this
            <template v-if="item.data?.pull">in <RouterLink :to="pullLink(repo, Number(item.data.pull))">#{{ item.data.pull }}</RouterLink></template>
            <template v-else-if="str(item, 'commit')">in <RouterLink :to="commitLink(repo, str(item, 'commit'))" class="sha">{{ shortSha(str(item, "commit")) }}</RouterLink></template>
            <template v-else>{{ reasons[str(item, "state_reason")] ?? "" }}</template>
          </template>
          <template v-else-if="item.kind === 'referenced'">
            <template v-if="referrer(item)">
              mentioned this in <RouterLink :to="referrerLink(referrer(item)!)">{{ referrer(item)!.title }} {{ shortRef(repo, referrer(item)!.repo, referrer(item)!.number) }}</RouterLink>
              <template v-if="referrer(item)!.merged"> (merged)</template><template v-else-if="referrer(item)!.state === 'closed'"> (closed)</template>
            </template>
            <template v-else>mentioned this</template>
          </template>
          <template v-else-if="item.kind === 'reopened'">reopened this</template>
          <template v-else-if="item.kind === 'typed'">
            <template v-if="typeOf(item, 'from')">changed the type from <strong>{{ typeOf(item, "from") }}</strong> to</template><template v-else>added the type</template>
            <strong>{{ typeOf(item, "type") }}</strong>
          </template>
          <template v-else-if="item.kind === 'untyped'">removed the type <strong>{{ typeOf(item, "type") }}</strong></template>
          <template v-else-if="item.kind === 'field_changed'">
            <template v-if="!fieldTo(item)">cleared <strong>{{ str(item, "field") }}</strong></template>
            <template v-else>set <strong>{{ str(item, "field") }}</strong> to <strong>{{ fieldTo(item) }}</strong></template>
          </template>
          <template v-else-if="item.kind === 'estimated'">
            <template v-if="num(item, 'minutes')">estimated this at {{ formatMinutes(num(item, "minutes")) }}</template>
            <template v-else>removed the estimate</template>
          </template>
          <template v-else-if="item.kind === 'time_spent'">
            {{ num(item, "minutes") < 0 ? "took back" : "spent" }} {{ formatMinutes(Math.abs(num(item, "minutes"))) }} on this, on {{ str(item, "spent_on") }}
          </template>
          <template v-else-if="item.kind === 'transferred'">moved this here from another repository, where it was #{{ str(item, "from_number") }}</template>
          <template v-else-if="item.kind === 'renamed'">changed the title from <del>{{ str(item, "from") }}</del> to <ins>{{ str(item, "to") }}</ins></template>
          <template v-else-if="item.kind === 'labeled' || item.kind === 'unlabeled'">
            {{ item.kind === "labeled" ? "added" : "removed" }}
            <LabelChip :name="label(item).name ?? ''" :color="label(item).color ?? '#808080'" />
          </template>
          <template v-else-if="item.kind === 'assigned'">{{ whom(item) === nameOf(item.actor) ? "self-assigned this" : `assigned ${whom(item)}` }}</template>
          <template v-else-if="item.kind === 'unassigned'">{{ whom(item) === nameOf(item.actor) ? "removed their assignment" : `unassigned ${whom(item)}` }}</template>
          <template v-else-if="item.kind === 'milestoned'">added this to <strong>{{ str(item, "milestone") }}</strong></template>
          <template v-else-if="item.kind === 'demilestoned'">removed this from <strong>{{ str(item, "milestone") }}</strong></template>
          <template v-else-if="item.kind === 'locked'">locked this {{ locks[str(item, "reason")] ?? "" }}</template>
          <template v-else-if="item.kind === 'made_confidential'">made this confidential</template>
          <template v-else-if="item.kind === 'made_public'">made this public</template>
          <span v-else-if="item.kind === 'agent_task_started' || item.kind === 'agent_task_held'">
            asked <span class="mono strong">{{ str(item, "agent") }}</span> to
            <template v-if="item.data?.parent">follow up <RouterLink :to="agentTaskLink(repo, Number(item.data.parent))">task #{{ item.data.parent }}</RouterLink></template>
            <template v-else>work on this</template> in
            <RouterLink :to="agentTaskLink(repo, taskNo(item))">task #{{ taskNo(item) }}</RouterLink
            ><template v-if="item.kind === 'agent_task_held'">, held: {{ heldFor[str(item, "reason")] ?? str(item, "reason") }}</template>
          </span>
          <span v-else-if="item.kind === 'agent_task_pull_opened'">
            opened <RouterLink :to="pullLink(repo, Number(item.data?.pull))">#{{ item.data?.pull }}</RouterLink> for
            <RouterLink :to="agentTaskLink(repo, taskNo(item))">task #{{ taskNo(item) }}</RouterLink>
          </span>
          <span v-else-if="item.kind === 'agent_task_finished'">
            {{ ended[str(item, "state")] ?? "ended" }} <RouterLink :to="agentTaskLink(repo, taskNo(item))">task #{{ taskNo(item) }}</RouterLink>
            <template v-if="str(item, 'reason') === 'budget'"> (over its budget)</template>
            <template v-else-if="str(item, 'reason') === 'no_workflow'"> (no workflow takes it)</template>
          </span>
          <template v-else-if="item.kind === 'override_started'">
            <span>started an emergency override of this repository's rules, until <time :datetime="str(item, 'ends_at')">{{ absoluteTime(str(item, "ends_at")) }}</time>: <q>{{ str(item, "reason") }}</q></span>
          </template>
          <template v-else-if="item.kind === 'override_ended'">ended an emergency override</template>
          <template v-else-if="item.kind === 'evidence_created'">
            added evidence <RouterLink :to="{ hash: evidenceHash(num(item, 'number')) }" class="strong">{{ str(item, "name") }}</RouterLink>
          </template>
          <template v-else-if="item.kind === 'evidence_deleted'">
            deleted evidence <strong>{{ str(item, "name") }}</strong><template v-if="num(item, 'versions')"> and its {{ plural(num(item, "versions"), "version") }}</template>
          </template>
          <template v-else-if="RELATION_KINDS.includes(item.kind)">
            {{ relationText(item.kind) }}
            <RouterLink v-if="other(item).repository" :to="issueLink(splitName(other(item).repository!), other(item).number!)">
              {{ other(item).title }} {{ shortRef(repo, splitName(other(item).repository!), other(item).number!) }}
            </RouterLink>
            <template v-else-if="str(item, 'reason') === 'deleted'">an issue that was deleted</template>
            <template v-if="str(item, 'reason') === 'transferred'"> when a repository moved to another owner</template>
          </template>
          <template v-else>unlocked this</template>
          <RelTime :at="item.at" />
        </div>
        <slot v-else name="event" :item="item">
          <div class="event small secondary">
            <Icon name="dot-fill" class="muted" /><Byline :who="item.actor" /> {{ item.kind.replace(/_/g, " ") }} <RelTime :at="item.at" />
          </div>
        </slot>
      </template>
      <LoadMore v-if="t.timeline.next" :loading="t.timeline.loadingMore" @more="t.timeline.more" />

      <slot name="before-composer" />
      <form v-if="t.canComment || (closable && can.close)" class="composer box" @submit.prevent="comment">
        <header class="box-header"><h2 class="h2">Add a comment</h2></header>
        <div class="composer-body">
          <p v-if="i.locked && can.comment" class="small secondary"><Icon name="lock" :size="12" /> Locked: only those who triage may comment.</p>
          <p v-if="i.confidential" class="small secondary"><Icon name="eye-closed" :size="12" /> Confidential: only those who see this issue see your comment.</p>
          <label for="ic-body" class="sr-only">Comment</label>
          <MarkdownInput id="ic-body" v-model="draft" rows="6" placeholder="Markdown is supported" :disabled="!t.canComment" />
          <label v-if="t.canComment" class="choice">
            <input v-model="secret" type="checkbox" />
            <span
              ><strong>Confidential</strong>
              <span class="help"
                >Only you and people who can read confidential issues here will see this comment{{ i.confidential ? ", not this issue's author or assignees" : "" }}. It
                stays confidential.</span
              ></span
            >
          </label>
          <div class="form-actions">
            <template v-if="closable && can.close">
              <template v-if="i.state === 'open'">
                <template v-if="noun === 'issue'">
                  <label for="ic-reason" class="sr-only">Close as</label>
                  <select id="ic-reason" v-model="closeAs" class="input input-small">
                    <option value="completed">Completed</option>
                    <option value="not_planned">Not planned</option>
                    <option value="duplicate">Duplicate</option>
                  </select>
                </template>
                <button type="button" class="btn" :disabled="t.busy" @click="setState('closed')">
                  <Icon :name="noun === 'issue' ? 'issue-closed' : 'git-pull-request-closed'" />{{ draft.trim() ? "Close with comment" : `Close ${noun}` }}
                </button>
              </template>
              <button v-else type="button" class="btn" :disabled="t.busy" @click="setState('open')"><Icon name="issue-reopened" />Reopen</button>
            </template>
            <button v-if="t.canComment" type="submit" class="btn btn-primary" :disabled="t.busy || !draft.trim()">{{ secret ? "Comment confidentially" : "Comment" }}</button>
          </div>
        </div>
      </form>
      <p v-else-if="!signedIn" class="box box-empty">Sign in to comment.</p>
    </div>

    <aside class="side" aria-label="Details">
      <slot name="sidebar-top" />
      <ChatPanel v-if="signedIn" :repo="repo" :number="i.number" @copied="t.refresh()" />
      <section class="side-section" aria-labelledby="s-assignees">
        <div class="side-head">
          <h2 id="s-assignees" class="h2">Assignees</h2>
          <button v-if="can.triage" type="button" class="btn btn-small icon-btn" aria-label="Edit assignees" :aria-expanded="open.assignees" @click="open.assignees = !open.assignees">
            <Icon name="gear" />
          </button>
        </div>
        <form v-if="open.assignees" class="field-row" @submit.prevent="assign">
          <label for="ia-login" class="sr-only">Login to assign</label>
          <input id="ia-login" v-model="assignee" class="input input-small grow" placeholder="Login" autocomplete="off" spellcheck="false" />
          <button type="submit" class="btn btn-small" :disabled="t.busy || !assignee.trim()">Assign</button>
        </form>
        <p v-if="open.assignees && i.confidential" class="small secondary">Whoever you assign can read this confidential issue.</p>
        <p v-if="i.imported_assignees?.length" class="small secondary">Before the import: {{ i.imported_assignees.map((a) => a.login).join(", ") }} on {{ from({ login: "ghost", imported: i.imported_assignees[0]! }) }}.</p>
        <p v-if="!i.assignees.length" class="small muted">
          No one<template v-if="can.triage && signedIn"> · <button type="button" class="link-button" @click="t.assign(session.user!.login)">assign yourself</button></template>
        </p>
        <ul v-else class="people">
          <li v-for="a in i.assignees" :key="a.login">
            <Avatar :name="a.login" :src="a.avatar_url" :size="20" />
            <span class="login">{{ a.login }}</span>
            <button v-if="open.assignees" type="button" class="btn btn-small icon-btn" :aria-label="`Unassign ${a.login}`" @click="t.unassign(a.login)"><Icon name="x" /></button>
          </li>
        </ul>
      </section>
      <section class="side-section" aria-labelledby="s-labels">
        <div class="side-head">
          <h2 id="s-labels" class="h2">Labels</h2>
          <button v-if="can.triage" type="button" class="btn btn-small icon-btn" aria-label="Edit labels" :aria-expanded="open.labels" @click="openLabels">
            <Icon name="gear" />
          </button>
        </div>
        <ul v-if="open.labels" class="picker" aria-label="Choose labels">
          <li v-for="l in t.labels" :key="l.id">
            <label class="choice">
              <input type="checkbox" :checked="hasLabel(l.id)" :disabled="t.busy" @change="t.toggleLabel(l)" />
              <span class="chip-wrap"><LabelChip :name="l.name" :color="l.color" /></span>
            </label>
          </li>
          <li v-if="!t.labels.length" class="small muted">No labels yet.</li>
        </ul>
        <p v-if="!i.labels.length" class="small muted">None</p>
        <div v-else class="chips">
          <LabelChip v-for="l in i.labels" :key="l.id" :name="l.name" :color="l.color" :description="l.description" :to="issuesLink(repo, { labels: l.name })" />
        </div>
      </section>
      <section class="side-section" aria-labelledby="s-milestone">
        <div class="side-head">
          <h2 id="s-milestone" class="h2">Milestone</h2>
          <button v-if="can.triage" type="button" class="btn btn-small icon-btn" aria-label="Edit milestone" :aria-expanded="open.milestone" @click="openMilestones">
            <Icon name="gear" />
          </button>
        </div>
        <ul v-if="open.milestone" class="picker" aria-label="Choose a milestone">
          <li v-for="m in t.milestones" :key="m.id">
            <button type="button" class="link-button" :aria-pressed="i.milestone?.id === m.id" @click="(t.setMilestone(m), (open.milestone = false))">{{ m.title }}</button>
          </li>
          <li v-if="i.milestone"><button type="button" class="link-button" @click="(t.setMilestone(null), (open.milestone = false))">Clear the milestone</button></li>
          <li v-if="!t.milestones.length" class="small muted">No open milestones.</li>
        </ul>
        <p v-if="!i.milestone" class="small muted">None</p>
        <RouterLink v-else :to="issuesLink(repo, { milestone: i.milestone.id })" class="small">
          <Icon name="milestone" :size="12" />{{ i.milestone.title }}
        </RouterLink>
      </section>
      <IssuePlanning v-if="!i.pull_request" :t="t" :repo="repo" />
      <Confidentiality v-if="!i.pull_request" :t="t" />
      <slot name="sidebar-bottom" />
      <FollowThread v-if="session.user?.kind === 'user'" :id="i.id" :repo="repo" :number="i.number" />
      <section v-if="can.triage || can.delete" class="side-section" aria-label="Actions">
        <template v-if="!i.pull_request && can.triage">
          <button v-if="!moving.open" type="button" class="link-button" @click="moving.open = true"><Icon name="arrow-right" />Transfer issue</button>
          <form v-else class="stack-small" @submit.prevent="transfer">
            <label for="it-to" class="small">To repository (owner/name)</label>
            <input id="it-to" v-model="moving.to" class="input input-small" required pattern="[^/]+/[^/]+" placeholder="acme/site" />
            <div class="field-row">
              <button type="submit" class="btn btn-small" :disabled="moving.busy">Transfer</button>
              <button type="button" class="btn btn-small" @click="moving.open = false">Cancel</button>
            </div>
            <p v-if="moving.error" role="alert" class="text-danger small">{{ moving.error }}</p>
          </form>
        </template>
        <template v-if="pinnable">
          <button type="button" class="link-button" @click="togglePin"><Icon name="pin" />{{ pinnedHere ? "Unpin issue" : "Pin issue" }}</button>
          <p v-if="pinError" role="alert" class="text-danger small">{{ pinError }}</p>
        </template>
        <template v-if="can.triage">
          <button v-if="i.locked" type="button" class="link-button" :disabled="t.busy" @click="t.unlock()"><Icon name="unlock" />Unlock conversation</button>
          <div v-else class="field-row">
            <label for="il-reason" class="sr-only">Lock reason</label>
            <select id="il-reason" v-model="lockReason" class="input input-small">
              <option value="">No reason</option>
              <option value="off_topic">Off-topic</option>
              <option value="too_heated">Too heated</option>
              <option value="resolved">Resolved</option>
              <option value="spam">Spam</option>
            </select>
            <button type="button" class="btn btn-small" :disabled="t.busy" @click="t.lock(lockReason)"><Icon name="lock" />Lock</button>
          </div>
        </template>
        <template v-if="can.delete">
          <button v-if="!confirmDelete" type="button" class="link-button text-danger" @click="confirmDelete = true"><Icon name="trash" />Delete {{ noun }}</button>
          <div v-else class="field-row">
            <button type="button" class="btn btn-small btn-danger" :disabled="t.busy" @click="remove">Delete #{{ i.number }}</button>
            <button type="button" class="btn btn-small" @click="confirmDelete = false">Keep</button>
          </div>
        </template>
      </section>
    </aside>
  </div>
</template>

<style scoped>
.alert {
  margin: 0 0 var(--space-3);
}

.layout {
  display: grid;
  grid-template-columns: minmax(0, 1fr) 256px;
  gap: var(--space-6);
}

@media (width < 768px) {
  .layout {
    grid-template-columns: 1fr;
  }
}

.event {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-1) var(--space-2);
  padding-left: var(--space-4);
}

.composer-body {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  padding: var(--space-3);
  background: var(--color-surface-box-body);
  border-radius: 0 0 var(--radius-default) var(--radius-default);
}

.composer .form-actions {
  justify-content: flex-end;
}

.h2 {
  margin: 0;
  font-size: var(--font-size-sm);
  font-weight: var(--font-weight-semibold);
}

.side {
  display: flex;
  flex-direction: column;
}

.side :slotted(.side-section),
.side-section {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  padding: var(--space-3) 0;
  border-bottom: var(--border-width) solid var(--color-border-subtle);
}

.side-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.icon-btn {
  padding: 0 6px;
}

.people,
.picker {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
}

.people li {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.people .login {
  flex: 1;
}

.chip-wrap {
  display: block;
}

.chips {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-1);
}

.grow {
  flex: 1;
  min-width: 0;
}

.input-small {
  height: var(--control-height-small);
  padding: 0 8px;
}

.link-button {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-text-link);
  font: inherit;
  font-size: var(--font-size-sm);
  cursor: pointer;
  text-align: left;
}

.link-button[aria-pressed="true"] {
  font-weight: var(--font-weight-semibold);
}

.link-button.text-danger {
  color: var(--color-danger-text);
}
</style>
