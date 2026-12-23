// A release's form and files: what the API needs, without the API.

/** Where a release's file is downloaded: the address stays the same. */
export const assetURL = (r: { owner: string; repo: string }, tag: string, name: string): string =>
  `/api/ui/repos/${[r.owner, r.repo].map(encodeURIComponent).join("/")}/tags/${encodeURIComponent(tag)}/release/assets/${encodeURIComponent(name)}`;

/** Why tag can't be a tag's name, or "": git's rules, as the server has them. */
export function checkTag(tag: string): string {
  if (!tag) return "Name the tag.";
  if (tag.length > 255) return "The tag's name is too long.";
  // eslint-disable-next-line no-control-regex
  if (/[\x00-\x20\x7f~^:?*[\\]/.test(tag)) return "A tag can't have spaces or any of ~ ^ : ? * [ \\";
  if (/^[-/]|\/$|\.$|\/\/|\.\.|@\{|(^|\/)\.|\.lock(\/|$)/.test(tag) || tag === "@") return "That isn't a name git takes for a tag.";
  return "";
}

export const MAX_ASSET = 2 * 1024 ** 3;

/** Files to add to a release that has some: one of the same name replaces what was picked before; one it has is refused. */
export function pick<F extends { name: string; size: number }>(has: readonly string[], picked: readonly F[], more: Iterable<F>): { files: F[]; refused: string } {
  let files = [...picked];
  let refused = "";
  for (const f of more) {
    if (has.includes(f.name)) refused = `The release has ${f.name} already; remove that one first.`;
    else if (f.size > MAX_ASSET) refused = `${f.name} is over 2 GiB.`;
    else files = [...files.filter((x) => x.name !== f.name), f];
  }
  return { files, refused };
}
