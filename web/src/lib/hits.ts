// Issues and pull requests as a search or a list of similar ones gives
// them: where each links to, and the icon for its state.
import type { components } from "@/api/schema";
import type { IconName } from "@/icons.gen";
import { issueLink, pullLink } from "./links";

export type IssueHit = components["schemas"]["IssueSearchHit"];

export const hitRepo = (h: IssueHit) => ({ owner: h.repository.owner, repo: h.repository.name });
export const hitLink = (h: IssueHit) => (h.pull_request ? pullLink(hitRepo(h), h.number) : issueLink(hitRepo(h), h.number));
export function hitIcon(h: IssueHit): { name: IconName; cls: string; label: string } {
  if (h.pull_request) {
    if (h.merged) return { name: "git-merge", cls: "merged", label: "Merged pull request" };
    if (h.state === "closed") return { name: "git-pull-request-closed", cls: "text-danger", label: "Closed pull request" };
    if (h.draft) return { name: "git-pull-request", cls: "muted", label: "Draft pull request" };
    return { name: "git-pull-request", cls: "text-success", label: "Open pull request" };
  }
  if (h.state === "open") return { name: "issue-opened", cls: "text-success", label: "Open issue" };
  if (h.state_reason === "not_planned" || h.state_reason === "duplicate") return { name: "skip", cls: "muted", label: "Closed as not planned" };
  return { name: "issue-closed", cls: "done", label: "Closed issue" };
}
