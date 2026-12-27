// An issue's conversation, which a pull request shares at its number: the
// issue (rendered), its timeline, and every write the page can make, each
// followed by a quiet reload. IssuePage and PullPage both use it.
import { computed, reactive, ref, type Ref } from "vue";
import { api } from "@/api/client";
import type { Issue, IssueComment, IssueRef, Label, Milestone, ReactionContent, TimelineItem } from "@/api/types";
import type { RepoRef } from "./links";
import { ApiError, call, useLoad, type Loaded } from "./load";
import { callSettled, done, failure } from "./mutate";
import { usePaged, type Paged } from "./paged";
import { session } from "./session";

export type CloseReason = "completed" | "not_planned" | "duplicate";
export type LockReason = "" | "off_topic" | "too_heated" | "resolved" | "spam";

/** The thread as the page sees it: reactive, refs unwrapped. */
export interface Thread {
  at: RepoRef & { number: number };
  issue: Loaded<Issue>;
  timeline: Paged<TimelineItem>;
  busy: boolean;
  error: string;
  canReact: boolean;
  canComment: boolean;
  /** A parent all of whose sub-issues closing this one closed: offered for closing, never closed for them. */
  offer: IssueRef | null;
  /** Extra reloads after each write (a pull request reloads itself too). */
  also: (() => Promise<void>)[];
  refresh: () => Promise<void>;
  act: (f: () => Promise<unknown>) => Promise<void>;
  update: (body: Record<string, unknown>) => Promise<void>;
  comment: (body: string, confidential?: boolean) => Promise<void>;
  setState: (state: "open" | "closed", reason: CloseReason, comment: string, confidential?: boolean) => Promise<void>;
  editComment: (c: IssueComment, body: string) => Promise<void>;
  removeComment: (c: IssueComment) => Promise<void>;
  reactIssue: (content: ReactionContent, on: boolean) => Promise<void>;
  reactComment: (c: IssueComment, content: ReactionContent, on: boolean) => Promise<void>;
  labels: Label[];
  milestones: Milestone[];
  loadLabels: () => Promise<void>;
  loadMilestones: () => Promise<void>;
  toggleLabel: (l: Label) => Promise<void>;
  assign: (login: string) => Promise<void>;
  unassign: (login: string) => Promise<void>;
  setMilestone: (m: Milestone | null) => Promise<void>;
  lock: (reason: LockReason) => Promise<void>;
  unlock: () => Promise<void>;
  remove: () => Promise<boolean>;
}

export function useThread(repo: Ref<RepoRef>, number: Ref<number>, archived: () => boolean): Thread {
  const at = computed(() => ({ ...repo.value, number: number.value }));
  const key = computed(() => `${repo.value.owner}/${repo.value.repo}#${number.value}`);
  const getIssue = () => call(api.GET("/repos/{owner}/{repo}/issues/{number}", { params: { path: at.value, query: { render: "html" } } }));
  const getTimeline = (cursor?: string) =>
    call(api.GET("/repos/{owner}/{repo}/issues/{number}/timeline", { params: { path: at.value, query: { render: "html", limit: 100, ...(cursor ? { cursor } : {}) } } }));
  const issue = useLoad(key, getIssue);
  const timeline = usePaged(key, getTimeline);
  const busy = ref(false);
  const error = ref("");
  const also: (() => Promise<void>)[] = [];
  const offer = ref<IssueRef | null>(null);

  async function refresh() {
    const [fresh, tl] = await Promise.all([getIssue(), getTimeline(), ...also.map((f) => f())]);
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
    } catch (e) {
      error.value = failure(e);
      busy.value = false;
      return;
    }
    try {
      await refresh();
    } catch (e) {
      // Done, and no longer theirs to see: an assignee off a confidential issue.
      if (e instanceof ApiError && e.status === 404) issue.error = e;
      else error.value = failure(e);
    } finally {
      busy.value = false;
    }
  }
  const i = () => issue.data;
  const canReact = computed(() => !!session.user && !archived() && (!i()?.locked || !!i()?.viewer_can.triage));
  const canComment = computed(() => !!i()?.viewer_can.comment && !archived());

  const patch = (body: Record<string, unknown>) => callSettled(api.PATCH("/repos/{owner}/{repo}/issues/{number}", { params: { path: at.value }, body }));
  const post = (body: string, confidential = false) =>
    callSettled(api.POST("/repos/{owner}/{repo}/issues/{number}/comments", { params: { path: at.value }, body: confidential ? { body, confidential } : { body } }));
  const cpath = (c: IssueComment) => ({ ...at.value, comment_id: c.id });

  const labels = ref<Label[]>([]);
  const milestones = ref<Milestone[]>([]);
  const hasLabel = (l: Label) => !!i()?.labels.some((x) => x.id === l.id);

  return reactive({
    at,
    issue,
    timeline,
    busy,
    error,
    canReact,
    canComment,
    offer,
    also,
    refresh,
    act,
    update: (body: Record<string, unknown>) => act(() => patch(body)),
    comment: (body: string, confidential = false) => act(() => post(body, confidential)),
    setState: (state: "open" | "closed", reason: CloseReason, comment: string, confidential = false) =>
      act(async () => {
        if (comment.trim()) await post(comment, confidential);
        const r = await patch(state === "closed" ? { state, state_reason: reason } : { state });
        offer.value = r.parent_ready_to_close ?? null;
      }),
    editComment: (c: IssueComment, body: string) =>
      act(() => callSettled(api.PATCH("/repos/{owner}/{repo}/issues/{number}/comments/{comment_id}", { params: { path: cpath(c) }, body: { body } }))),
    removeComment: (c: IssueComment) => act(() => done(api.DELETE("/repos/{owner}/{repo}/issues/{number}/comments/{comment_id}", { params: { path: cpath(c) } }))),
    reactIssue: (content: ReactionContent, on: boolean) =>
      act(() =>
        on
          ? callSettled(api.POST("/repos/{owner}/{repo}/issues/{number}/reactions", { params: { path: at.value }, body: { content } }))
          : done(api.DELETE("/repos/{owner}/{repo}/issues/{number}/reactions/{content}", { params: { path: { ...at.value, content } } })),
      ),
    reactComment: (c: IssueComment, content: ReactionContent, on: boolean) =>
      act(() =>
        on
          ? callSettled(api.POST("/repos/{owner}/{repo}/issues/{number}/comments/{comment_id}/reactions", { params: { path: cpath(c) }, body: { content } }))
          : done(api.DELETE("/repos/{owner}/{repo}/issues/{number}/comments/{comment_id}/reactions/{content}", { params: { path: { ...cpath(c), content } } })),
      ),
    labels,
    milestones,
    loadLabels: async () => {
      if (!labels.value.length)
        labels.value = (await call(api.GET("/repos/{owner}/{repo}/labels", { params: { path: repo.value, query: { limit: 100 } } }))).items.filter((l) => !l.archived);
    },
    loadMilestones: async () => {
      if (!milestones.value.length)
        milestones.value = (await call(api.GET("/repos/{owner}/{repo}/milestones", { params: { path: repo.value, query: { state: "open", limit: 100 } } }))).items;
    },
    toggleLabel: (l: Label) =>
      act(() =>
        hasLabel(l)
          ? callSettled(api.DELETE("/repos/{owner}/{repo}/issues/{number}/labels/{label_id}", { params: { path: { ...at.value, label_id: l.id } } }))
          : callSettled(api.POST("/repos/{owner}/{repo}/issues/{number}/labels", { params: { path: at.value }, body: { labels: [l.name] } })),
      ),
    assign: (login: string) => act(() => callSettled(api.POST("/repos/{owner}/{repo}/issues/{number}/assignees", { params: { path: at.value }, body: { assignees: [login] } }))),
    unassign: (login: string) => act(() => callSettled(api.DELETE("/repos/{owner}/{repo}/issues/{number}/assignees/{login}", { params: { path: { ...at.value, login } } }))),
    setMilestone: (m: Milestone | null) => act(() => patch(m ? { milestone: m.id } : { clear_milestone: true })),
    lock: (reason: LockReason) => act(() => done(api.PUT("/repos/{owner}/{repo}/issues/{number}/lock", { params: { path: at.value }, body: reason ? { reason } : {} }))),
    unlock: () => act(() => done(api.DELETE("/repos/{owner}/{repo}/issues/{number}/lock", { params: { path: at.value } }))),
    remove: async () => {
      busy.value = true;
      try {
        await done(api.DELETE("/repos/{owner}/{repo}/issues/{number}", { params: { path: at.value } }));
        return true;
      } catch (e) {
        error.value = failure(e);
        return false;
      } finally {
        busy.value = false;
      }
    },
  }) as unknown as Thread;
}

/** A timeline item's data field as a string ("" when absent). */
export function num(t: TimelineItem, k: string): number {
  const v = (t.data as Record<string, unknown> | undefined)?.[k];
  return typeof v === "number" ? v : 0;
}

export function str(t: TimelineItem, k: string): string {
  const v = (t.data as Record<string, unknown> | undefined)?.[k];
  return typeof v === "string" ? v : "";
}
