<script setup lang="ts">
// One pull request: the header (state, branches, counts) and its tabs.
// Conversation is the issue at the same number (Conversation.vue) with
// reviews, merge events and the merge box added; Commits and Files
// changed compare head with the merge base; Evidence lists what was
// published about it, with a line under the description, and
// #evidence-N opens one beside any tab. Every write reloads the pull
// request, its reviews and line comments, its evidence, and the
// conversation.
import StatusIcon from "@/components/checks/StatusIcon.vue";
import VerifiedBadge from "@/components/VerifiedBadge.vue";
import { computed, onUnmounted, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import type { MergeMethod, PullReview, PullReviewComment, PullStackMerge, TimelineItem } from "@/api/types";
import Avatar from "@/components/Avatar.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import SafeHtml from "@/components/SafeHtml.vue";
import ClosingLinks from "@/components/issues/ClosingLinks.vue";
import Conversation from "@/components/issues/Conversation.vue";
import IssueHeader from "@/components/issues/IssueHeader.vue";
import StateBadge from "@/components/issues/StateBadge.vue";
import MergeBox from "@/components/pulls/MergeBox.vue";
import StackBox from "@/components/pulls/StackBox.vue";
import PullFiles, { type Draft } from "@/components/pulls/PullFiles.vue";
import PullImpact from "@/components/graph/PullImpact.vue";
import TierTag from "@/components/graph/TierTag.vue";
import ReviewThread from "@/components/pulls/ReviewThread.vue";
import EvidenceList from "@/components/evidence/EvidenceList.vue";
import EvidencePanel from "@/components/evidence/EvidencePanel.vue";
import { evidenceFromHash, evidenceHash } from "@/lib/evidence";
import { useEvidence } from "@/lib/evidenceCalls";
import Byline from "@/components/Byline.vue";
import { from, nameOf } from "@/lib/byline";
import { plural, shortSha } from "@/lib/format";
import { commitLink, param, pullLink, pullsLink, treeLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { callSettled, done } from "@/lib/mutate";
import { useRepo } from "@/lib/repo";
import { headLabel, headRepo } from "@/lib/pulls";
import { groupThreads } from "@/lib/reviews";
import { str, useThread } from "@/lib/thread";

const route = useRoute();
const router = useRouter();
const { ref: repoRef, repo } = useRepo();
const number = computed(() => Number(param(route.params.number)));
const at = computed(() => ({ ...repoRef.value, number: number.value }));
const key = computed(() => `${repoRef.value.owner}/${repoRef.value.repo}!${number.value}`);
const TABS: Record<string, string> = { "pull-files": "files", "pull-commits": "commits", "pull-impact": "impact", "pull-evidence": "evidence" };
const tab = computed(() => TABS[String(route.name)] ?? "");
// The Impact tab shows the code's structure, so it needs code read access.
const canImpact = computed(() => !!repo.data?.viewer_permissions?.includes("repo.contents.read"));

const getPull = () => call(api.GET("/repos/{owner}/{repo}/pulls/{number}", { params: { path: at.value } }));
const getReviews = () => call(api.GET("/repos/{owner}/{repo}/pulls/{number}/reviews", { params: { path: at.value, query: { render: "html" } } })).then((p) => p.items);
async function getComments(): Promise<PullReviewComment[]> {
  const out: PullReviewComment[] = [];
  let cursor: string | undefined;
  for (let n = 0; n < 20; n++) {
    const p = await call(
      api.GET("/repos/{owner}/{repo}/pulls/{number}/comments", { params: { path: at.value, query: { render: "html", limit: 100, ...(cursor ? { cursor } : {}) } } }),
    );
    out.push(...p.items);
    cursor = p.next_cursor ?? undefined;
    if (!cursor) break;
  }
  return out;
}
const pull = useLoad(key, getPull);
const reviews = useLoad(key, getReviews);
const comments = useLoad(key, getComments);
const t = useThread(repoRef, number, () => !!repo.data?.archived);
t.also.push(
  async () => void (pull.data = await getPull()),
  async () => void (reviews.data = await getReviews()),
  async () => void (comments.data = await getComments()),
);
const p = computed(() => pull.data);
const evidence = useEvidence(t, true);
const evidenceOutdated = computed(() => (evidence.data ?? []).filter((a) => a.outdated).length);
const opened = computed(() => evidenceFromHash(route.hash));
// After a write in the panel: the pull request, its timeline and the list again.
const reread = () => t.act(async () => {});

// The stack it's in, read again when it moves (a restack, a merge).
const stackNote = ref("");
watch(key, () => (stackNote.value = ""));
const stack = useLoad(
  () => (pull.data ? `${key.value}@${pull.data.base.ref}@${pull.data.head.sha}@${pull.data.merged}@${pull.data.issue.state}` : ""),
  () => (pull.data ? call(api.GET("/repos/{owner}/{repo}/pulls/{number}/stack", { params: { path: at.value } })).catch(() => undefined) : Promise.resolve(undefined)),
);
// Show it when there's more than this one, or one merged below it,
// or while what the last restack or stack merge did is still to say.
const inStack = computed(() => !!stack.data && (stack.data.pulls.length > 1 || !!stack.data.pulls[0]?.restack || !!stackNote.value));
const below = computed(() => stack.data?.pulls.find((e) => e.current)?.below);
const canMergeHere = computed(() => !!repo.data?.viewer_permissions?.includes("repo.pulls.merge") && !repo.data?.archived);

// Its review tier: a tag on the Impact tab when a ruleset reviews by tier,
// in full there. Read again while a graph build may change it.
const tierRound = ref(0);
const tier = useLoad(
  () => `${key.value}@${pull.data?.head.sha ?? ""}#${tierRound.value}`,
  () =>
    pull.data && !pull.data.merged
      ? call(api.GET("/repos/{owner}/{repo}/pulls/{number}/review-tier", { params: { path: { ...repoRef.value, number: pull.data.number } } })).catch(() => undefined)
      : Promise.resolve(undefined),
);
let tierTimer: ReturnType<typeof setTimeout> | undefined;
watch(
  () => tier.data?.graph.state,
  (s) => {
    clearTimeout(tierTimer);
    if (s === "building") tierTimer = setTimeout(() => tierRound.value++, 15000);
  },
);
onUnmounted(() => clearTimeout(tierTimer));
const i = computed(() => t.issue.data);
const open = computed(() => p.value?.issue.state === "open" && !p.value.merged);
const writable = computed(() => !repo.data?.archived && !!repo.data?.viewer_permissions?.includes("repo.pulls.create"));
const canComment = computed(() => open.value && writable.value && (!i.value?.locked || !!i.value?.viewer_can.triage));

// The commits, for the Commits tab.
const commits = useLoad(
  () => (tab.value === "commits" && p.value ? `${p.value.merge_base_sha}..${p.value.head.sha || p.value.merge_commit_sha}` : ""),
  () =>
    tab.value === "commits" && p.value
      ? call(api.GET("/repos/{owner}/{repo}/compare", { params: { path: repoRef.value, query: { base: p.value.merge_base_sha, head: p.value.head.sha || p.value.merge_commit_sha || "" } } }))
      : Promise.resolve(undefined),
);

// Writes.
const merge = (body: { method: MergeMethod; sha: string; delete_branch: boolean; commit_title?: string }) =>
  t.act(() => done(api.PUT("/repos/{owner}/{repo}/pulls/{number}/merge", { params: { path: at.value }, body })));
const queue = (on: boolean) =>
  t.act(() =>
    on
      ? callSettled(api.PUT("/repos/{owner}/{repo}/pulls/{number}/queue", { params: { path: at.value } })).then(() => undefined)
      : done(api.DELETE("/repos/{owner}/{repo}/pulls/{number}/queue", { params: { path: at.value } })),
  );
const autoMerge = (body: { method?: MergeMethod; commit_title?: string } | null) =>
  t.act(() =>
    body
      ? done(api.PUT("/repos/{owner}/{repo}/pulls/{number}/auto-merge", { params: { path: at.value }, body }))
      : done(api.DELETE("/repos/{owner}/{repo}/pulls/{number}/auto-merge", { params: { path: at.value } })),
  );
const updateBranch = (method: "merge" | "rebase") =>
  t.act(() => done(api.PUT("/repos/{owner}/{repo}/pulls/{number}/update-branch", { params: { path: at.value }, body: { method, sha: p.value!.head.sha } })));
const restack = () =>
  t.act(async () => {
    const r = await call(api.PUT("/repos/{owner}/{repo}/pulls/{number}/restack", { params: { path: at.value } }));
    const moved = r.above.filter((x) => x.rebased).length;
    stackNote.value =
      `Moved onto ${r.to_base}` +
      (r.rebased ? ", its own commits rebased" : r.reason ? `, but its head wasn't rebased: ${r.reason}${r.conflicts.length ? ` (${r.conflicts.join(", ")})` : ""}` : "") +
      (moved ? `; ${moved} above it followed.` : ".");
  });
const mergeStack = (body: { method: MergeMethod; sha: string; delete_branches: boolean }) =>
  t.act(async () => {
    const res = await call(api.PUT("/repos/{owner}/{repo}/pulls/{number}/stack/merge", { params: { path: at.value }, body }));
    if (!("merged" in res)) {
      stackNote.value = "Merging the stack waits on an approval.";
      return;
    }
    const r: PullStackMerge = res;
    const n = r.merged.map((m) => `#${m.number}`).join(", ");
    stackNote.value = r.stopped
      ? `${n ? `Merged ${n}, then stopped` : "Stopped"} at #${r.stopped.number}: ${r.stopped.detail}`
      : `Merged ${n}.`;
  });
const setDraft = (draft: boolean) => t.act(() => done(api.PATCH("/repos/{owner}/{repo}/pulls/{number}", { params: { path: at.value }, body: { draft } })));
const lineComment = (d: Draft) =>
  t.act(() => done(api.POST("/repos/{owner}/{repo}/pulls/{number}/comments", { params: { path: at.value }, body: { ...d, commit_sha: p.value!.head.sha } })));
const files = ref<InstanceType<typeof PullFiles>>();
/** Your pending review: the server shows it only to you. */
const pending = computed(() => reviews.data?.find((r) => r.state === "pending"));
const later = (d: Draft) =>
  t.act(async () => {
    let id = pending.value?.id;
    if (!id) {
      const r = await call(api.POST("/repos/{owner}/{repo}/pulls/{number}/reviews", { params: { path: at.value }, body: { event: "pending", commit_sha: p.value!.head.sha } }));
      id = r.id;
    }
    await done(api.POST("/repos/{owner}/{repo}/pulls/{number}/comments", { params: { path: at.value }, body: { ...d, review_id: id, commit_sha: p.value!.head.sha } }));
  });
const review = (event: "approve" | "request_changes" | "comment", body: string) =>
  t.act(async () => {
    const extra = { commit_sha: p.value!.head.sha, ...(body.trim() ? { body } : {}) };
    if (pending.value)
      await done(api.POST("/repos/{owner}/{repo}/pulls/{number}/reviews/{review_id}/submission", { params: { path: { ...at.value, review_id: pending.value.id } }, body: { event, ...extra } }));
    else await done(api.POST("/repos/{owner}/{repo}/pulls/{number}/reviews", { params: { path: at.value }, body: { event, ...extra } }));
    files.value?.reviewed();
  });
const discard = () => t.act(() => done(api.DELETE("/repos/{owner}/{repo}/pulls/{number}/reviews/{review_id}", { params: { path: { ...at.value, review_id: pending.value!.id } } })));
// Applying pushes to the head: in a fork, viewer_can.update_branch says you may.
const canApply = computed(
  () =>
    open.value &&
    !repo.data?.archived &&
    !!p.value?.head.sha &&
    (p.value.head.cross_repo ? p.value.viewer_can.update_branch : !!repo.data?.viewer_permissions?.includes("repo.branches.write")),
);
const apply = (c: PullReviewComment) => t.act(() => done(api.POST("/repos/{owner}/{repo}/pulls/{number}/suggestions", { params: { path: at.value }, body: { comment_ids: [c.id] } })));
const reply = (root: PullReviewComment, body: string) =>
  t.act(() => done(api.POST("/repos/{owner}/{repo}/pulls/{number}/comments", { params: { path: at.value }, body: { body, in_reply_to: root.id, side: root.side } })));
const resolve = (root: PullReviewComment, on: boolean) =>
  t.act(() =>
    on
      ? done(api.PUT("/repos/{owner}/{repo}/pulls/{number}/comments/{comment_id}/resolution", { params: { path: { ...at.value, comment_id: root.id } } }))
      : done(api.DELETE("/repos/{owner}/{repo}/pulls/{number}/comments/{comment_id}/resolution", { params: { path: { ...at.value, comment_id: root.id } } })),
  );
const editRC = (c: PullReviewComment, body: string) =>
  t.act(() => done(api.PATCH("/repos/{owner}/{repo}/pulls/{number}/comments/{comment_id}", { params: { path: { ...at.value, comment_id: c.id } }, body: { body } })));
const removeRC = (c: PullReviewComment) => t.act(() => done(api.DELETE("/repos/{owner}/{repo}/pulls/{number}/comments/{comment_id}", { params: { path: { ...at.value, comment_id: c.id } } })));
const reviewer = ref("");
const reviewerKind = ref<"person" | "team">("person");
const requestReviewer = () =>
  t.act(async () => {
    const v = reviewer.value.trim();
    await done(
      api.POST("/repos/{owner}/{repo}/pulls/{number}/requested-reviewers", {
        params: { path: at.value },
        body: reviewerKind.value === "team" ? { team_reviewers: [v] } : { reviewers: [v] },
      }),
    );
    reviewer.value = "";
  });
const unrequestTeam = (team: string) => t.act(() => done(api.DELETE("/repos/{owner}/{repo}/pulls/{number}/requested-teams/{team}", { params: { path: { ...at.value, team } } })));
const unrequest = (login: string) => t.act(() => done(api.DELETE("/repos/{owner}/{repo}/pulls/{number}/requested-reviewers/{login}", { params: { path: { ...at.value, login } } })));
const dismissing = ref("");
const dismissMessage = ref("");
const dismiss = (r: PullReview) =>
  t.act(async () => {
    await done(api.PUT("/repos/{owner}/{repo}/pulls/{number}/reviews/{review_id}/dismissal", { params: { path: { ...at.value, review_id: r.id } }, body: { message: dismissMessage.value } }));
    dismissing.value = "";
    dismissMessage.value = "";
  });

// Reviews and their threads, for the conversation.
/** Threads begun outside a review ("Comment now"), oldest first. */
// Threads begun outside a review: in the timeline where it has an entry
// for one (line_commented), and in a box above the merge box otherwise
// (those from before there were such entries).
const loneThreads = computed(() => new Map(groupThreads(comments.data ?? []).filter((th) => !th[0]!.review_id).map((th) => [th[0]!.id, th])));
const placed = computed(() => new Set(t.timeline.items.filter((i) => i.kind === "line_commented").map((i) => str(i, "comment_id"))));
const loose = computed(() => [...loneThreads.value.values()].filter((th) => !placed.value.has(th[0]!.id)));
const threadAt = (item: TimelineItem) => loneThreads.value.get(str(item, "comment_id"));
const reviewById = computed(() => new Map((reviews.data ?? []).map((r) => [r.id, r])));
const threadsOf = (reviewId: string): PullReviewComment[][] => {
  const all = comments.data ?? [];
  return all.filter((c) => c.review_id === reviewId && !c.in_reply_to).map((root) => [root, ...all.filter((c) => c.in_reply_to === root.id)]);
};
/** Latest verdict per reviewer, for the sidebar. */
const verdicts = computed(() => {
  const m = new Map<string, PullReview>();
  for (const r of reviews.data ?? []) if (r.state !== "commented" && r.state !== "pending") m.set(`${r.author.login} ${from(r.author)} ${nameOf(r.author)}`, r);
  return [...m.values()];
});
const verdictWords: Record<string, string> = { approved: "approved", changes_requested: "requested changes", commented: "reviewed", dismissed: "reviewed (dismissed)" };
const methodWords: Record<string, string> = { merge: "", squash: " (squashed)", rebase: " (rebased)", fast_forward: " (fast-forward)" };
// Why auto-merge went off: by hand, or because it couldn't go on.
const autoOff: Record<string, string> = {
  disabled: "turned off auto-merge",
  queued: "Auto-merge added this to the merge queue",
  closed: "no longer auto-merges this: it was closed",
  no_permission: "no longer auto-merges this: they may no longer merge it",
  credential_ended: "no longer auto-merges this: the sign-in it ran as ended",
  hidden_from_agents: "no longer auto-merges this: it changes a file hidden from agents",
};
/** A timeline entry's number field, or 0. */
const num = (item: TimelineItem, k: string) => {
  const v = (item.data as Record<string, unknown> | undefined)?.[k];
  return typeof v === "number" ? v : 0;
};
/** Things that happen on their own (put out of the queue, auto-merge acting) are told without an actor. */
const actorless = (item: TimelineItem) =>
  (item.kind === "removed_from_merge_queue" && str(item, "reason") !== "dequeued") ||
  (item.kind === "auto_merge_disabled" && str(item, "reason") === "queued");
/** A timeline entry's boolean field. */
const conflicts = (item: TimelineItem) => {
  const v = (item.data as Record<string, unknown> | undefined)?.["conflicts"];
  return Array.isArray(v) ? v.filter((x): x is string => typeof x === "string") : [];
};
const flag = (item: TimelineItem, k: string) => (item.data as Record<string, unknown> | undefined)?.[k] === true;
// Why it left the queue: taken out, or put out.
const dequeueReasons: Record<string, string> = {
  dequeued: "removed this from the merge queue",
  closed: "Left the merge queue: it was closed",
  draft: "Left the merge queue: it became a draft",
  head_moved: "Left the merge queue: its branch was pushed to",
  conflicts: "Left the merge queue: it conflicts with the base",
  base_missing: "Left the merge queue: the base branch is gone",
  no_merge_queue: "Left the merge queue: the base no longer has one",
};
function dequeueWords(reason: string): string {
  if (reason.startsWith("checks failed")) return `Left the merge queue: ${reason}`;
  return dequeueReasons[reason] ?? "removed this from the merge queue";
}
const headWords: Record<string, string> = {
  merge: "updated the branch, merging the base in",
  rebase: "rebased the branch on the base",
  suggestions: "applied suggested changes",
};
/** A review request's person, or its team. */
const who = (item: TimelineItem) => str(item, "reviewer") || str(item, "imported_reviewer") || (str(item, "team") ? `the ${str(item, "team")} team` : "someone");
const triage = computed(() => !!i.value?.viewer_can.triage && open.value);
const review_ = (item: TimelineItem) => reviewById.value.get(str(item, "review_id"));
</script>

<template>
  <div class="container page">
    <ErrorState v-if="pull.error || t.issue.error" :error="(pull.error ?? t.issue.error)!" />
    <Loading v-else-if="!p || !i" />
    <template v-else>
      <IssueHeader :t="t">
        <template #badge><StateBadge :state="i.state" pull :merged="p.merged" :draft="p.draft" /></template>
        <template #sub>
          <span class="secondary">
            <Byline :who="(p.merged && p.merged_by) || i.author" />
            <template v-if="p.merged"> merged {{ plural(p.commits, "commit") }} into </template>
            <template v-else> wants to merge {{ plural(p.commits, "commit") }} into </template>
            <RouterLink :to="treeLink(repoRef, p.base.ref)" class="branch">{{ p.base.ref }}</RouterLink> from
            <RouterLink v-if="p.head.sha && headRepo(p, repoRef)" :to="treeLink(headRepo(p, repoRef)!, p.head.ref)" class="branch">{{ headLabel(p) }}</RouterLink>
            <span v-else class="branch">{{ headLabel(p) }}</span>
            <template v-if="below && !p.merged">
              · stacked on <RouterLink :to="pullLink(repoRef, below)">#{{ below }}</RouterLink>
            </template>
          </span>
        </template>
        <nav class="pull-tabs" aria-label="Pull request">
          <RouterLink :to="pullLink(repoRef, p.number)" :class="{ on: tab === '' }" :aria-current="tab === '' ? 'page' : undefined">
            <Icon name="comment-discussion" />Conversation <span class="count">{{ i.comments }}</span>
          </RouterLink>
          <RouterLink :to="pullLink(repoRef, p.number, 'commits')" :class="{ on: tab === 'commits' }" :aria-current="tab === 'commits' ? 'page' : undefined">
            <Icon name="git-commit" />Commits <span class="count">{{ p.commits }}</span>
          </RouterLink>
          <RouterLink :to="pullLink(repoRef, p.number, 'files')" :class="{ on: tab === 'files' }" :aria-current="tab === 'files' ? 'page' : undefined">
            <Icon name="file" />Files changed <span class="count">{{ p.changed_files }}</span>
          </RouterLink>
          <RouterLink :to="pullLink(repoRef, p.number, 'evidence')" :class="{ on: tab === 'evidence' }" :aria-current="tab === 'evidence' ? 'page' : undefined">
            <Icon name="beaker" />Evidence <span class="count">{{ evidence.data?.length ?? 0 }}</span>
          </RouterLink>
          <RouterLink v-if="canImpact" :to="pullLink(repoRef, p.number, 'impact')" :class="{ on: tab === 'impact' }" :aria-current="tab === 'impact' ? 'page' : undefined">
            <Icon name="graph" />Impact
            <TierTag v-if="tier.data?.rulesets.length" :tier="tier.data.tier" :title="`Review tier ${tier.data.tier}`" class="tab-tier" />
          </RouterLink>
          <span class="spacer" />
          <span class="small"><span class="add">+{{ p.additions }}</span> <span class="del">−{{ p.deletions }}</span></span>
        </nav>
      </IssueHeader>

      <Conversation v-if="tab === ''" :t="t" :repo="repoRef" noun="pull request" :closable="!p.merged" @deleted="router.push(pullsLink(repoRef))">
        <template v-if="evidence.data?.length" #after-body>
          <p class="evidence-line small secondary">
            <Icon name="beaker" class="muted" />
            <RouterLink :to="pullLink(repoRef, p.number, 'evidence')">{{ plural(evidence.data.length, "piece") }} of evidence</RouterLink>
            <template v-if="evidenceOutdated">, {{ evidenceOutdated }} outdated by later pushes</template>:
            <template v-for="(a, k) in evidence.data.slice(0, 5)" :key="a.id"
              ><template v-if="k">, </template><RouterLink :to="{ hash: evidenceHash(a.number) }">{{ a.name }}</RouterLink></template
            ><template v-if="evidence.data.length > 5">, …</template>
          </p>
        </template>
        <template #event="{ item }">
          <article v-if="item.kind === 'reviewed' && review_(item)" :id="`review-${review_(item)!.id}`" class="review box">
            <header class="box-header review-head">
              <Icon
                :name="review_(item)!.state === 'approved' ? 'check' : review_(item)!.state === 'changes_requested' ? 'x' : 'eye'"
                :class="review_(item)!.state === 'approved' ? 'text-success' : review_(item)!.state === 'changes_requested' ? 'text-danger' : 'muted'"
              />
              <Avatar :name="nameOf(review_(item)!.author)" :src="review_(item)!.author.avatar_url" :size="20" />
              <Byline :who="review_(item)!.author" />
              <span>{{ verdictWords[review_(item)!.state] }}</span>
              <span class="muted small"><RelTime :at="review_(item)!.submitted_at" /></span>
              <span v-if="review_(item)!.stale" class="tag tag-outline" title="The branch has changed since">Outdated</span>
              <span v-if="review_(item)!.state === 'dismissed'" class="tag tag-outline">Dismissed</span>
              <span v-if="review_(item)!.imported && (review_(item)!.state === 'approved' || review_(item)!.state === 'changes_requested')" class="tag tag-outline" title="It was given before the import. Review it here for it to count.">Doesn't count here</span>
              <span class="spacer" />
              <template v-if="p.viewer_can.merge && open && !review_(item)!.imported && (review_(item)!.state === 'approved' || review_(item)!.state === 'changes_requested')">
                <button v-if="dismissing !== review_(item)!.id" type="button" class="btn btn-small" @click="dismissing = review_(item)!.id">Dismiss</button>
              </template>
            </header>
            <div class="review-body">
              <form v-if="dismissing === review_(item)!.id" class="field-row" @submit.prevent="dismiss(review_(item)!)">
                <label for="dm" class="sr-only">Why it is dismissed</label>
                <input id="dm" v-model="dismissMessage" class="input grow" placeholder="Why it no longer applies" maxlength="1000" />
                <button type="submit" class="btn btn-small btn-danger" :disabled="t.busy || !dismissMessage.trim()">Dismiss review</button>
                <button type="button" class="btn btn-small" @click="dismissing = ''">Cancel</button>
              </form>
              <p v-if="review_(item)!.dismiss_message" class="small secondary">Dismissed by {{ nameOf(review_(item)!.dismissed_by) }}: {{ review_(item)!.dismiss_message }}</p>
              <SafeHtml v-if="review_(item)!.body_html" :html="review_(item)!.body_html!" />
              <ReviewThread
                v-for="th in threadsOf(review_(item)!.id)"
                :key="th[0]!.id"
                :comments="th"
                :can-reply="canComment"
                :busy="t.busy"
                show-path
                :can-apply="canApply"
                @apply="apply"
                @reply="reply"
                @resolve="resolve"
                @edit="editRC"
                @remove="removeRC"
              />
            </div>
          </article>
          <article v-else-if="item.kind === 'line_commented' && threadAt(item)" class="lone box">
            <header class="box-header review-head">
              <Icon name="comment" class="muted" />
              <Avatar v-if="item.actor" :name="item.actor.login" :src="item.actor.avatar_url" :size="20" />
              <strong>{{ item.actor?.login ?? "ghost" }}</strong>
              <span>commented on the code</span>
              <span class="muted small"><RelTime :at="item.at" /></span>
            </header>
            <div class="review-body">
              <ReviewThread
                :comments="threadAt(item)!"
                :can-reply="canComment"
                :can-apply="canApply"
                :busy="t.busy"
                show-path
                @apply="apply"
                @reply="reply"
                @resolve="resolve"
                @edit="editRC"
                @remove="removeRC"
              />
            </div>
          </article>
          <div v-else-if="item.kind === 'line_commented'" class="event small secondary">
            <Icon name="comment" class="muted" />
            <Avatar v-if="item.actor" :name="item.actor.login" :src="item.actor.avatar_url" :size="16" />
            <strong>{{ item.actor?.login ?? "ghost" }}</strong>{{ " " }}
            commented on <span class="mono">{{ str(item, "path") }}</span> (since deleted)
            <RelTime :at="item.at" />
          </div>
          <div v-else class="event small secondary">
            <Icon
              :name="item.kind === 'merged' ? 'git-merge' : item.kind.endsWith('merge_queue') ? 'git-merge-queue' : item.kind.startsWith('auto_merge') ? 'clock' : item.kind === 'head_updated' ? 'git-commit' : item.kind.startsWith('review') ? 'eye' : item.kind === 'base_changed' ? 'git-branch' : item.kind === 'restacked' ? 'stack' : 'git-pull-request'"
              class="muted"
            />
            <template v-if="!actorless(item)">
              <Avatar v-if="item.actor" :name="nameOf(item.actor)" :src="item.actor.avatar_url" :size="16" />
              <Byline :who="item.actor" />{{ " " }}
            </template>
            <template v-if="item.kind === 'merged'">
              merged <RouterLink v-if="str(item, 'sha')" :to="commitLink(repoRef, str(item, 'sha'))" class="sha">{{ shortSha(str(item, "sha")) }}</RouterLink> into
              <strong>{{ str(item, "base") }}</strong>{{ methodWords[str(item, "method")] ?? "" }}<template v-if="flag(item, 'merge_queue')"> via the merge queue</template>
            </template>
            <template v-else-if="item.kind === 'base_changed'">changed the base from <strong>{{ str(item, "from") }}</strong> to <strong>{{ str(item, "to") }}</strong></template>
            <template v-else-if="item.kind === 'restacked'">
              <template v-if="str(item, 'base_to')">restacked this from <strong>{{ str(item, "base_from") }}</strong> onto <strong>{{ str(item, "base_to") }}</strong></template>
              <template v-else>restacked this</template>
              after <RouterLink :to="pullLink(repoRef, num(item, 'pull'))">#{{ num(item, "pull") }}</RouterLink>
              {{ str(item, "base_to") ? "merged" : "moved" }}<template v-if="str(item, 'head_to')">, rebasing it to
                <RouterLink :to="commitLink(repoRef, str(item, 'head_to'))" class="sha">{{ shortSha(str(item, "head_to")) }}</RouterLink></template
              ><template v-else-if="str(item, 'reason')">; its head wasn't rebased ({{ str(item, "reason") }}<template v-if="conflicts(item).length">: {{ conflicts(item).join(", ") }}</template>)</template>
            </template>
            <template v-else-if="item.kind === 'head_updated'">
              {{ headWords[str(item, "method")] ?? "pushed to the branch" }}
              <RouterLink v-if="str(item, 'to')" :to="commitLink(repoRef, str(item, 'to'))" class="sha">{{ shortSha(str(item, "to")) }}</RouterLink>
            </template>
            <template v-else-if="item.kind === 'added_to_merge_queue'">added this to the <strong>{{ str(item, "base") }}</strong> merge queue<template v-if="num(item, 'position')"> (number {{ num(item, "position") }})</template></template>
            <template v-else-if="item.kind === 'removed_from_merge_queue'">{{ dequeueWords(str(item, "reason")) }}</template>
            <template v-else-if="item.kind === 'auto_merge_enabled'">turned on auto-merge<template v-if="str(item, 'method')"> ({{ str(item, "method").replace("_", "-") }})</template></template>
            <template v-else-if="item.kind === 'auto_merge_disabled'">{{ autoOff[str(item, "reason")] ?? "turned off auto-merge" }}</template>
            <template v-else-if="item.kind === 'converted_to_draft'">marked this as a draft</template>
            <template v-else-if="item.kind === 'ready_for_review'">marked this ready for review</template>
            <template v-else-if="item.kind === 'review_requested'">requested a review from <strong>{{ who(item) }}</strong></template>
            <template v-else-if="item.kind === 'review_request_removed'">removed the review request for <strong>{{ who(item) }}</strong></template>
            <template v-else-if="item.kind === 'review_dismissed'">dismissed a review<template v-if="str(item, 'message')">: {{ str(item, "message") }}</template></template>
            <template v-else-if="item.kind === 'reviewed'">reviewed</template>
            <template v-else>{{ item.kind.replace(/_/g, " ") }}</template>
            <RelTime :at="item.at" />
          </div>
        </template>
        <template #before-composer>
          <section v-if="loose.length" class="box" aria-labelledby="loose-h">
            <h2 id="loose-h" class="box-header h2">Comments on the code</h2>
            <div class="review-body">
              <ReviewThread
                v-for="th in loose"
                :key="th[0]!.id"
                :comments="th"
                :can-reply="canComment"
                :can-apply="canApply"
                :busy="t.busy"
                show-path
                @apply="apply"
                @reply="reply"
                @resolve="resolve"
                @edit="editRC"
                @remove="removeRC"
              />
            </div>
          </section>
          <StackBox
            v-if="inStack && stack.data"
            :stack="stack.data"
            :pull="p"
            :repo="repoRef"
            :busy="t.busy"
            :can-merge="canMergeHere"
            :note="stackNote"
            @restack="restack"
            @merge="mergeStack"
          />
          <MergeBox :pull="p" :repo="repoRef" :busy="t.busy" @merge="merge" @update="updateBranch" @draft="setDraft" @auto="autoMerge" @queue="queue" @override="t.refresh()" />
        </template>
        <template #sidebar-top>
          <section class="side-section" aria-labelledby="s-reviewers">
            <div class="side-head"><h2 id="s-reviewers" class="h2">Reviewers</h2></div>
            <form v-if="triage" class="field-row" @submit.prevent="requestReviewer">
              <label for="rq-kind" class="sr-only">Person or team</label>
              <select id="rq-kind" v-model="reviewerKind" class="input input-small">
                <option value="person">Person</option>
                <option value="team">Team</option>
              </select>
              <label for="rq-login" class="sr-only">{{ reviewerKind === "team" ? "Team slug" : "Login" }}</label>
              <input id="rq-login" v-model="reviewer" class="input input-small grow" :placeholder="reviewerKind === 'team' ? 'Team slug' : 'Login'" autocomplete="off" spellcheck="false" />
              <button type="submit" class="btn btn-small" :disabled="t.busy || !reviewer.trim()">Request</button>
            </form>
            <p v-if="p.imported_reviewers?.length" class="small secondary">Asked before the import: {{ p.imported_reviewers.map((a) => a.login).join(", ") }} on {{ from({ login: "ghost", imported: p.imported_reviewers[0]! }) }}.</p>
            <p v-if="!p.requested_reviewers.length && !p.requested_teams.length && !verdicts.length" class="small muted">None yet</p>
            <ul class="people">
              <li v-for="r in verdicts" :key="r.id">
                <Avatar :name="nameOf(r.author)" :src="r.author.avatar_url" :size="20" />
                <span class="login"><Byline :who="r.author" /></span>
                <Icon
                  :name="r.state === 'approved' ? 'check' : r.state === 'changes_requested' ? 'x' : 'skip'"
                  :class="r.imported ? 'muted' : r.state === 'approved' ? 'text-success' : r.state === 'changes_requested' ? 'text-danger' : 'muted'"
                  :label="(verdictWords[r.state] ?? r.state) + (r.imported ? ' before the import, so it doesn\'t count here' : '')"
                />
              </li>
              <li v-for="r in p.requested_reviewers" :key="r.login">
                <Avatar :name="r.login" :src="r.avatar_url" :size="20" />
                <span class="login">{{ r.login }}</span>
                <Icon name="clock" class="muted" label="Review requested" />
                <button v-if="triage" type="button" class="btn btn-small icon-btn" :aria-label="`Remove the request for ${r.login}`" @click="unrequest(r.login)"><Icon name="x" /></button>
              </li>
              <li v-for="tm in p.requested_teams" :key="tm.slug">
                <Icon name="people" class="muted" />
                <span class="login">{{ tm.name }} <span class="muted small">(team)</span></span>
                <Icon name="clock" class="muted" label="Review requested" />
                <button v-if="triage" type="button" class="btn btn-small icon-btn" :aria-label="`Remove the request for team ${tm.name}`" @click="unrequestTeam(tm.slug)"><Icon name="x" /></button>
              </li>
            </ul>
          </section>
          <ClosingLinks :repo="repoRef" :items="p.closes" :merged="p.merged" />
        </template>
      </Conversation>

      <section v-else-if="tab === 'commits'" class="box" aria-label="Commits">
        <ErrorState v-if="commits.error" :error="commits.error" />
        <Loading v-else-if="commits.loading || !commits.data" />
        <ul v-else class="list">
          <li v-for="c in commits.data.commits" :key="c.id" class="box-row">
            <Avatar :name="c.author.name" :size="20" />
            <span class="strong">{{ c.author.name }}</span>
            <RouterLink :to="commitLink(repoRef, c.id)" class="link-plain ellipsis">{{ c.subject }}</RouterLink>
            <VerifiedBadge :v="c.verification" />
            <StatusIcon :repo="repoRef" :sha="c.id" />
            <span class="spacer" />
            <RouterLink :to="commitLink(repoRef, c.id)" class="sha">{{ shortSha(c.id) }}</RouterLink>
            <RelTime :at="c.committer.date" class="muted small" />
          </li>
        </ul>
      </section>

      <PullImpact v-else-if="tab === 'impact'" :repo="repoRef" :pull="p" :tier="tier.data" />

      <EvidenceList v-else-if="tab === 'evidence'" :at="t.at" pull tab :list="evidence" :can-add="t.canComment" @changed="reread" />

      <template v-else>
        <p v-if="t.error" class="text-danger" role="alert">{{ t.error }}</p>
        <PullFiles
          ref="files"
          :pull="p"
          :repo="repoRef"
          :comments="comments.data ?? []"
          :pending="pending"
          :can-apply="canApply"
          :can-comment="canComment"
          :can-review="p.viewer_can.review"
          :busy="t.busy"
          @comment="lineComment"
          @later="later"
          @discard="discard"
          @apply="apply"
          @review="review"
          @reply="reply"
          @resolve="resolve"
          @edit="editRC"
          @remove="removeRC"
        />
      </template>
      <EvidencePanel v-if="opened" :key="opened" :at="t.at" pull :number="opened" @close="router.replace({ hash: '' })" @changed="reread" />
    </template>
  </div>
</template>

<style scoped>
.evidence-line {
  margin: 0;
  padding-left: var(--space-4);
}

.evidence-line .icon {
  margin-right: var(--space-1);
  vertical-align: text-bottom;
}

.tab-tier {
  margin-left: var(--space-1);
  font-size: 11px;
}

.branch {
  padding: 0 6px;
  color: var(--color-text-default);
  border-radius: var(--radius-default);
  background: var(--color-surface-inset);
  font-family: var(--font-mono);
  font-size: var(--font-size-sm);
}

.pull-tabs {
  display: flex;
  align-items: center;
  gap: var(--space-4);
  margin-top: var(--space-4);
  border-bottom: var(--border-width) solid var(--color-border-default);
  overflow-x: auto;
  scrollbar-width: none;
}

.pull-tabs a {
  display: inline-flex;
  flex: none;
  white-space: nowrap;
  align-items: center;
  gap: var(--space-1);
  padding: var(--space-2) var(--space-1);
  margin-bottom: -1px;
  border-bottom: 2px solid transparent;
  color: var(--color-text-secondary);
  text-decoration: none;
}

.pull-tabs a.on {
  border-bottom-color: var(--color-accent-border);
  color: var(--color-text-strong);
  font-weight: var(--font-weight-semibold);
}

.count {
  padding: 0 6px;
  border-radius: var(--radius-pill);
  background: var(--color-counter-bg);
  color: var(--color-counter-text);
  font-size: var(--font-size-xs);
}

.spacer {
  flex: 1;
}

.add {
  color: var(--color-diff-stat-add);
}

.del {
  color: var(--color-diff-stat-del);
}

.review-head {
  gap: var(--space-2);
  flex-wrap: wrap;
}

.review-body {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  padding: var(--space-3) var(--space-4);
  background: var(--color-surface-box-body);
  border-radius: 0 0 var(--radius-default) var(--radius-default);
}

.review-body:empty {
  display: none;
}

.event {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-1) var(--space-2);
  padding-left: var(--space-4);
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

.h2 {
  margin: 0;
  font-size: var(--font-size-sm);
  font-weight: var(--font-weight-semibold);
}

.people {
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

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}
</style>
