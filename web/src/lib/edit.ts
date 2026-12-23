// Changing files in the browser: who may, and what a changed file is as a
// commit's change. lib/commitFiles.ts makes the commit.
import type { components } from "@/api/schema";
import type { Repository } from "@/api/types";

export type CommitChange = components["schemas"]["CommitChange"];

/** Whether to offer editing at a ref: a commit id has no branch to commit to. */
export const mayEdit = (repo: Repository | undefined, ref: string): boolean =>
  !!repo && !repo.archived && !!repo.viewer_permissions?.includes("repo.branches.write") && !/^[0-9a-f]{40}([0-9a-f]{24})?$/.test(ref);

/** text with the line endings original had: a textarea turns CRLF into LF. */
export function keepEndings(original: string, text: string): string {
  const crlf = original.split("\r\n").length - 1;
  const lf = original.split("\n").length - 1 - crlf;
  return crlf > lf ? text.replace(/\r?\n/g, "\r\n") : text;
}

/** A path typed by a person, or why it can't be a file's. */
export function checkPath(path: string): string {
  if (!path) return "Give the file a name.";
  if (path.startsWith("/") || path.endsWith("/") || path.includes("//")) return "A path can't start or end with /, or have two together.";
  if (path.split("/").some((p) => p === "." || p === ".." || p.toLowerCase() === ".git")) return "A path can't have a part named ., .. or .git.";
  return "";
}

/** The change that takes a file from was to path with content (undefined: as it is), or undefined for none. */
export function changeOf(was: string, path: string, before: string, content: string | undefined): CommitChange | undefined {
  const same = content === undefined || content === before;
  if (was === path) return same ? undefined : { action: "update", path, content, encoding: "utf-8" };
  return { action: "move", from_path: was, path, ...(same ? {} : { content, encoding: "utf-8" as const }) };
}

/** A name for a new branch that login makes from base. */
export const branchName = (login: string, base: string, n: number) => `${login}/${base.replace(/^.*\//, "")}-patch-${n}`;

/** What the unit a line is indented with looks like in text: a tab, or two or four spaces. */
export function indentOf(text: string): string {
  if (/^\t/m.test(text)) return "\t";
  const first = /^( +)\S/m.exec(text);
  return first && first[1]!.length >= 4 ? "    " : "  ";
}
