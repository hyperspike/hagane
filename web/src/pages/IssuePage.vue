<script setup lang="ts">
// One issue: its title and state, the opening post and the timeline
// (comments and what happened), a composer, and a sidebar for labels,
// assignees and the milestone. Every control shows only when viewer_can
// says it will work; after a write the issue and timeline reload quietly
// (bodies come back rendered: render=html).
import { computed, reactive, ref } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import type { Issue, IssueComment, Label, Milestone, ReactionContent, TimelineItem } from "@/api/types";
import Avatar from "@/components/Avatar.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LabelChip from "@/components/LabelChip.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import CommentBox from "@/components/issues/CommentBox.vue";
import { issuesLink, param } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { callSettled, done, failure } from "@/lib/mutate";
import { usePaged } from "@/lib/paged";
import { useRepo } from "@/lib/repo";
import { session } from "@/lib/session";
import type { IconName } from "@/icons.gen";

const route = useRoute();
const router = useRouter();
const { ref: repoRef, repo } = useRepo();
const number = computed(() => Number(param(route.params.number)));
const at = computed(() => ({ ...repoRef.value, number: number.value }));
const key = computed(() => `${repoRef.value.owner}/${repoRef.value.repo}#${number.value}`);

const getIssue = () => call(api.GET("/repos/{owner}/{repo}/issues/{number}", { params: { path: at.value, query: { render: "html" } } }));
const issue = useLoad(key, getIssue);
const timeline = usePaged(key, (cursor) =>
  call(api.GET("/repos/{owner}/{repo}/issues/{number}/timeline", { params: { path: at.value, query: { render: "html", limit: 100, ...(cursor ? { cursor } : {}) } } })),
);

const i = computed(() => issue.data);
const can = computed(() => i.value?.viewer_can);
const signedIn = computed(() => !!session.user);
const canReact = computed(() => signedIn.value && !repo.data?.archived && (!i.value?.locked || !!can.value?.triage));

const busy = ref(false);
const error = ref("");
async function refresh() {
  const [fresh, tl] = await Promise.all([
    getIssue(),
    call(api.GET("/repos/{owner}/{repo}/issues/{number}/timeline", { params: { path: at.value, query: { render: "html", limit: 100 } } })),
  ]);
  issue.data = fresh;
  // Keep any further pages already shown; the first page is fresh.
  if (!timeline.next) {
    timeline.items = tl.items;
    timeline.next = tl.next_cursor ?? undefined;
  } else {
    timeline.items.splice(0, tl.items.length, ...tl.items);
  }
}
async function act(f: () => Promise<unknown>) {
  busy.value = true;
  error.value = "";
  try {
    await f();
    await refresh();
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}

// Title.
const editingTitle = ref(false);
const title = ref("");
const saveTitle = () =>
  act(async () => {
    await callSettled(api.PATCH("/repos/{owner}/{repo}/issues/{number}", { params: { path: at.value }, body: { title: title.value.trim() } }));
    editingTitle.value = false;
  });
const saveBody = (body: string) => act(() => callSettled(api.PATCH("/repos/{owner}/{repo}/issues/{number}", { params: { path: at.value }, body: { body } })));

// Composer, and closing or reopening with it.
const draft = ref("");
const closeAs = ref<"completed" | "not_planned" | "duplicate">("completed");
const comment = () =>
  act(async () => {
    await callSettled(api.POST("/repos/{owner}/{repo}/issues/{number}/comments", { params: { path: at.value }, body: { body: draft.value } }));
    draft.value = "";
  });
const setState = (state: "open" | "closed") =>
  act(async () => {
    if (draft.value.trim()) {
      await callSettled(api.POST("/repos/{owner}/{repo}/issues/{number}/comments", { params: { path: at.value }, body: { body: draft.value } }));
      draft.value = "";
    }
    await callSettled(
      api.PATCH("/repos/{owner}/{repo}/issues/{number}", { params: { path: at.value }, body: state === "closed" ? { state, state_reason: closeAs.value } : { state } }),
    );
  });

// Comments.
const cpath = (c: IssueComment) => ({ ...at.value, comment_id: c.id });
const editComment = (c: IssueComment, body: string) =>
  act(() => callSettled(api.PATCH("/repos/{owner}/{repo}/issues/{number}/comments/{comment_id}", { params: { path: cpath(c) }, body: { body } })));
const removeComment = (c: IssueComment) => act(() => done(api.DELETE("/repos/{owner}/{repo}/issues/{number}/comments/{comment_id}", { params: { path: cpath(c) } })));
const reactIssue = (content: ReactionContent, on: boolean) =>
  act(() =>
    on
      ? callSettled(api.POST("/repos/{owner}/{repo}/issues/{number}/reactions", { params: { path: at.value }, body: { content } }))
      : done(api.DELETE("/repos/{owner}/{repo}/issues/{number}/reactions/{content}", { params: { path: { ...at.value, content } } })),
  );
const reactComment = (c: IssueComment, content: ReactionContent, on: boolean) =>
  act(() =>
    on
      ? callSettled(api.POST("/repos/{owner}/{repo}/issues/{number}/comments/{comment_id}/reactions", { params: { path: cpath(c) }, body: { content } }))
      : done(api.DELETE("/repos/{owner}/{repo}/issues/{number}/comments/{comment_id}/reactions/{content}", { params: { path: { ...cpath(c), content } } })),
  );

// Sidebar: what a triager may change. The choices load when first opened.
const open = reactive({ labels: false, assignees: false, milestone: false });
const allLabels = ref<Label[]>([]);
const allMilestones = ref<Milestone[]>([]);
async function openLabels() {
  open.labels = !open.labels;
  if (open.labels && !allLabels.value.length)
    allLabels.value = (await call(api.GET("/repos/{owner}/{repo}/labels", { params: { path: repoRef.value, query: { limit: 100 } } }))).items.filter((l) => !l.archived);
}
async function openMilestones() {
  open.milestone = !open.milestone;
  if (open.milestone && !allMilestones.value.length)
    allMilestones.value = (await call(api.GET("/repos/{owner}/{repo}/milestones", { params: { path: repoRef.value, query: { state: "open", limit: 100 } } }))).items;
}
const hasLabel = (l: Label) => !!i.value?.labels.some((x) => x.id === l.id);
const toggleLabel = (l: Label) =>
  act(() =>
    hasLabel(l)
      ? callSettled(api.DELETE("/repos/{owner}/{repo}/issues/{number}/labels/{label_id}", { params: { path: { ...at.value, label_id: l.id } } }))
      : callSettled(api.POST("/repos/{owner}/{repo}/issues/{number}/labels", { params: { path: at.value }, body: { labels: [l.name] } })),
  );
const assignee = ref("");
const assign = () =>
  act(async () => {
    await callSettled(api.POST("/repos/{owner}/{repo}/issues/{number}/assignees", { params: { path: at.value }, body: { assignees: [assignee.value.trim()] } }));
    assignee.value = "";
  });
const assignMe = () =>
  act(() => callSettled(api.POST("/repos/{owner}/{repo}/issues/{number}/assignees", { params: { path: at.value }, body: { assignees: [session.user!.login] } })));
const unassign = (login: string) =>
  act(() => callSettled(api.DELETE("/repos/{owner}/{repo}/issues/{number}/assignees/{login}", { params: { path: { ...at.value, login } } })));
const setMilestone = (m: Milestone | null) =>
  act(async () => {
    await callSettled(api.PATCH("/repos/{owner}/{repo}/issues/{number}", { params: { path: at.value }, body: m ? { milestone: m.id } : { clear_milestone: true } }));
    open.milestone = false;
  });
const lockReason = ref<"" | "off_topic" | "too_heated" | "resolved" | "spam">("");
const lock = () =>
  act(() =>
    done(api.PUT("/repos/{owner}/{repo}/issues/{number}/lock", { params: { path: at.value }, body: lockReason.value ? { reason: lockReason.value } : {} })),
  );
const unlock = () => act(() => done(api.DELETE("/repos/{owner}/{repo}/issues/{number}/lock", { params: { path: at.value } })));
const confirmDelete = ref(false);
async function remove() {
  busy.value = true;
  try {
    await done(api.DELETE("/repos/{owner}/{repo}/issues/{number}", { params: { path: at.value } }));
    await router.push(issuesLink(repoRef.value));
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}

// Timeline events in words.
const reasons: Record<string, string> = { completed: "as completed", not_planned: "as not planned", duplicate: "as a duplicate" };
const locks: Record<string, string> = { off_topic: "as off-topic", too_heated: "as too heated", resolved: "as resolved", spam: "as spam" };
function str(t: TimelineItem, k: string): string {
  const v = (t.data as Record<string, unknown> | undefined)?.[k];
  return typeof v === "string" ? v : "";
}
function eventIcon(t: TimelineItem): IconName {
  return (
    {
      closed: "issue-closed",
      reopened: "issue-reopened",
      renamed: "pencil",
      labeled: "tag",
      unlabeled: "tag",
      assigned: "person",
      unassigned: "person",
      milestoned: "milestone",
      demilestoned: "milestone",
      locked: "lock",
      unlocked: "unlock",
    } as Record<string, IconName>
  )[t.kind] ?? "dot-fill";
}
const stateLabel = computed(() =>
  i.value?.state === "open" ? "Open" : i.value?.state_reason === "not_planned" || i.value?.state_reason === "duplicate" ? "Closed: not planned" : "Closed",
);
const canComment = computed(() => !!can.value?.comment && !repo.data?.archived);
</script>

<template>
  <div class="container page">
    <ErrorState v-if="issue.error" :error="issue.error" />
    <Loading v-else-if="!i" />
    <template v-else>
      <header class="issue-head">
        <form v-if="editingTitle" class="title-edit" @submit.prevent="saveTitle">
          <label for="it-title" class="sr-only">Title</label>
          <input id="it-title" v-model="title" class="input" maxlength="256" required />
          <button type="submit" class="btn btn-primary" :disabled="busy || !title.trim()">Save</button>
          <button type="button" class="btn" @click="editingTitle = false">Cancel</button>
        </form>
        <div v-else class="title-row">
          <h1 class="h">{{ i.title }} <span class="muted num">#{{ i.number }}</span></h1>
          <button v-if="can?.edit" type="button" class="btn btn-small" @click="(title = i.title), (editingTitle = true)">Edit</button>
        </div>
        <p class="sub">
          <span class="state" :class="i.state">
            <Icon :name="i.state === 'open' ? 'issue-opened' : i.state_reason === 'completed' || !i.state_reason ? 'issue-closed' : 'skip'" />{{ stateLabel }}
          </span>
          <span class="secondary">
            <strong>{{ i.author.login }}</strong> opened this <RelTime :at="i.created_at" /> · {{ i.comments }} comment{{ i.comments === 1 ? "" : "s" }}
          </span>
          <span v-if="i.locked" class="tag tag-outline"><Icon name="lock" :size="12" />Locked</span>
        </p>
      </header>
      <p v-if="error" class="text-danger alert" role="alert">{{ error }}</p>
      <div class="layout">
        <div class="stack main">
          <CommentBox
            id="issue-body"
            :author="i.author"
            :at="i.created_at"
            :body="i.body"
            :html="i.body_html"
            :reactions="i.reactions"
            :can-edit="i.viewer_can.edit"
            :can-delete="false"
            :can-react="canReact"
            badge="Author"
            :busy="busy"
            @save="saveBody"
            @react="reactIssue"
          />
          <ErrorState v-if="timeline.error" :error="timeline.error" />
          <Loading v-else-if="timeline.loading" />
          <template v-for="t in timeline.items" :key="t.id">
            <CommentBox
              v-if="t.kind === 'comment' && t.comment"
              :id="`comment-${t.comment.id}`"
              :author="t.comment.author"
              :at="t.comment.created_at"
              :edited="t.comment.edited_at"
              :body="t.comment.body"
              :html="t.comment.body_html"
              :reactions="t.comment.reactions"
              :can-edit="t.comment.viewer_can.edit"
              :can-delete="t.comment.viewer_can.delete"
              :can-react="canReact"
              :badge="t.comment.author.login === i.author.login ? 'Author' : ''"
              :busy="busy"
              @save="(b) => editComment(t.comment!, b)"
              @remove="removeComment(t.comment!)"
              @react="(c, on) => reactComment(t.comment!, c, on)"
            />
            <div v-else class="event small secondary">
              <Icon :name="eventIcon(t)" class="muted" />
              <Avatar v-if="t.actor" :name="t.actor.login" :src="t.actor.avatar_url" :size="16" />
              <strong>{{ t.actor?.login ?? "ghost" }}</strong>
              <template v-if="t.kind === 'closed'">closed this {{ reasons[str(t, 'state_reason')] ?? "" }}</template>
              <template v-else-if="t.kind === 'reopened'">reopened this</template>
              <template v-else-if="t.kind === 'renamed'">changed the title from <del>{{ str(t, "from") }}</del> to <ins>{{ str(t, "to") }}</ins></template>
              <template v-else-if="t.kind === 'labeled' || t.kind === 'unlabeled'">
                {{ t.kind === "labeled" ? "added" : "removed" }}
                <LabelChip :name="(t.data?.label as { name?: string })?.name ?? ''" :color="(t.data?.label as { color?: string })?.color ?? '#808080'" />
              </template>
              <template v-else-if="t.kind === 'assigned'">{{ str(t, "assignee") === t.actor?.login ? "self-assigned this" : `assigned ${str(t, "assignee")}` }}</template>
              <template v-else-if="t.kind === 'unassigned'">{{ str(t, "assignee") === t.actor?.login ? "removed their assignment" : `unassigned ${str(t, "assignee")}` }}</template>
              <template v-else-if="t.kind === 'milestoned'">added this to <strong>{{ str(t, "milestone") }}</strong></template>
              <template v-else-if="t.kind === 'demilestoned'">removed this from <strong>{{ str(t, "milestone") }}</strong></template>
              <template v-else-if="t.kind === 'locked'">locked this {{ locks[str(t, "reason")] ?? "" }}</template>
              <template v-else-if="t.kind === 'unlocked'">unlocked this</template>
              <template v-else>{{ t.kind.replace(/_/g, " ") }}</template>
              <RelTime :at="t.at" />
            </div>
          </template>
          <LoadMore v-if="timeline.next" :loading="timeline.loadingMore" @more="timeline.more" />

          <form v-if="canComment || can?.close" class="composer box" @submit.prevent="comment">
            <header class="box-header"><h2 class="h2">Add a comment</h2></header>
            <div class="composer-body">
              <p v-if="i.locked && can?.comment" class="small secondary"><Icon name="lock" :size="12" /> Locked: only those who triage may comment.</p>
              <label for="ic-body" class="sr-only">Comment</label>
              <textarea id="ic-body" v-model="draft" class="input" rows="6" placeholder="Markdown is supported" :disabled="!canComment" />
              <div class="form-actions">
                <template v-if="can?.close">
                  <template v-if="i.state === 'open'">
                    <label for="ic-reason" class="sr-only">Close as</label>
                    <select id="ic-reason" v-model="closeAs" class="input input-small">
                      <option value="completed">Completed</option>
                      <option value="not_planned">Not planned</option>
                      <option value="duplicate">Duplicate</option>
                    </select>
                    <button type="button" class="btn" :disabled="busy" @click="setState('closed')">
                      <Icon name="issue-closed" />{{ draft.trim() ? "Close with comment" : "Close issue" }}
                    </button>
                  </template>
                  <button v-else type="button" class="btn" :disabled="busy" @click="setState('open')"><Icon name="issue-reopened" />Reopen</button>
                </template>
                <button v-if="canComment" type="submit" class="btn btn-primary" :disabled="busy || !draft.trim()">Comment</button>
              </div>
            </div>
          </form>
          <p v-else-if="!signedIn" class="box box-empty">Sign in to comment.</p>
        </div>

        <aside class="side" aria-label="Details">
          <section class="side-section" aria-labelledby="s-assignees">
            <div class="side-head">
              <h2 id="s-assignees" class="h2">Assignees</h2>
              <button v-if="can?.triage" type="button" class="btn btn-small icon-btn" aria-label="Edit assignees" :aria-expanded="open.assignees" @click="open.assignees = !open.assignees">
                <Icon name="gear" />
              </button>
            </div>
            <form v-if="open.assignees" class="field-row" @submit.prevent="assign">
              <label for="ia-login" class="sr-only">Login to assign</label>
              <input id="ia-login" v-model="assignee" class="input input-small grow" placeholder="Login" autocomplete="off" spellcheck="false" />
              <button type="submit" class="btn btn-small" :disabled="busy || !assignee.trim()">Assign</button>
            </form>
            <p v-if="!i.assignees.length" class="small muted">
              No one<template v-if="can?.triage && signedIn"> · <button type="button" class="link-button" @click="assignMe">assign yourself</button></template>
            </p>
            <ul v-else class="people">
              <li v-for="a in i.assignees" :key="a.login">
                <Avatar :name="a.login" :src="a.avatar_url" :size="20" />
                <span class="login">{{ a.login }}</span>
                <button v-if="open.assignees" type="button" class="btn btn-small icon-btn" :aria-label="`Unassign ${a.login}`" @click="unassign(a.login)"><Icon name="x" /></button>
              </li>
            </ul>
          </section>
          <section class="side-section" aria-labelledby="s-labels">
            <div class="side-head">
              <h2 id="s-labels" class="h2">Labels</h2>
              <button v-if="can?.triage" type="button" class="btn btn-small icon-btn" aria-label="Edit labels" :aria-expanded="open.labels" @click="openLabels">
                <Icon name="gear" />
              </button>
            </div>
            <ul v-if="open.labels" class="picker" aria-label="Choose labels">
              <li v-for="l in allLabels" :key="l.id">
                <label class="choice">
                  <input type="checkbox" :checked="hasLabel(l)" :disabled="busy" @change="toggleLabel(l)" />
                  <span class="chip-wrap"><LabelChip :name="l.name" :color="l.color" /></span>
                </label>
              </li>
              <li v-if="!allLabels.length" class="small muted">No labels yet.</li>
            </ul>
            <p v-if="!i.labels.length" class="small muted">None</p>
            <div v-else class="chips">
              <LabelChip v-for="l in i.labels" :key="l.id" :name="l.name" :color="l.color" :description="l.description" :to="issuesLink(repoRef, { labels: l.name })" />
            </div>
          </section>
          <section class="side-section" aria-labelledby="s-milestone">
            <div class="side-head">
              <h2 id="s-milestone" class="h2">Milestone</h2>
              <button v-if="can?.triage" type="button" class="btn btn-small icon-btn" aria-label="Edit milestone" :aria-expanded="open.milestone" @click="openMilestones">
                <Icon name="gear" />
              </button>
            </div>
            <ul v-if="open.milestone" class="picker" aria-label="Choose a milestone">
              <li v-for="m in allMilestones" :key="m.id">
                <button type="button" class="link-button" :aria-pressed="i.milestone?.id === m.id" @click="setMilestone(m)">{{ m.title }}</button>
              </li>
              <li v-if="i.milestone"><button type="button" class="link-button" @click="setMilestone(null)">Clear the milestone</button></li>
              <li v-if="!allMilestones.length" class="small muted">No open milestones.</li>
            </ul>
            <p v-if="!i.milestone" class="small muted">None</p>
            <RouterLink v-else :to="issuesLink(repoRef, { milestone: i.milestone.id })" class="small">
              <Icon name="milestone" :size="12" />{{ i.milestone.title }}
            </RouterLink>
          </section>
          <section v-if="can?.triage || can?.delete" class="side-section" aria-label="Actions">
            <template v-if="can?.triage">
              <button v-if="i.locked" type="button" class="link-button" :disabled="busy" @click="unlock"><Icon name="unlock" />Unlock conversation</button>
              <div v-else class="field-row">
                <label for="il-reason" class="sr-only">Lock reason</label>
                <select id="il-reason" v-model="lockReason" class="input input-small">
                  <option value="">No reason</option>
                  <option value="off_topic">Off-topic</option>
                  <option value="too_heated">Too heated</option>
                  <option value="resolved">Resolved</option>
                  <option value="spam">Spam</option>
                </select>
                <button type="button" class="btn btn-small" :disabled="busy" @click="lock"><Icon name="lock" />Lock</button>
              </div>
            </template>
            <template v-if="can?.delete">
              <button v-if="!confirmDelete" type="button" class="link-button text-danger" @click="confirmDelete = true"><Icon name="trash" />Delete issue</button>
              <div v-else class="field-row">
                <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="remove">Delete #{{ i.number }}</button>
                <button type="button" class="btn btn-small" @click="confirmDelete = false">Keep</button>
              </div>
            </template>
          </section>
        </aside>
      </div>
    </template>
  </div>
</template>

<style scoped>
.issue-head {
  padding-bottom: var(--space-4);
  margin-bottom: var(--space-4);
  border-bottom: var(--border-width) solid var(--color-border-default);
}

.title-row,
.title-edit {
  display: flex;
  align-items: flex-start;
  gap: var(--space-2);
}

.title-edit .input {
  flex: 1;
}

.h {
  flex: 1;
  margin: 0;
  font-size: var(--font-size-h2);
  font-weight: var(--font-weight-regular);
}

.num {
  font-weight: var(--font-weight-regular);
}

.sub {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
  margin: var(--space-2) 0 0;
}

.state {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  height: 28px;
  padding: 0 12px;
  border-radius: var(--radius-pill);
  font-weight: var(--font-weight-medium);
  color: var(--color-state-open-text);
}

.state.open {
  background: var(--color-state-open-bg);
}

.state.closed {
  background: var(--color-danger-bg);
}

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
