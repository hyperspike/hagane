import type { PullReviewComment } from "@/api/types";

/** Line comments as threads: each its first comment, then its replies, in the order given. */
export function groupThreads(comments: readonly PullReviewComment[]): PullReviewComment[][] {
  const roots = new Map<string, PullReviewComment[]>();
  for (const c of comments) {
    const root = c.in_reply_to ?? c.id;
    if (!roots.has(root)) roots.set(root, []);
    roots.get(root)!.push(c);
  }
  return [...roots.values()].map((list) => {
    const r = list.find((c) => !c.in_reply_to) ?? list[0]!;
    return [r, ...list.filter((c) => c !== r)];
  });
}
