// Git LFS: a file in git that only points to the real one.

export interface LfsPointer {
  oid: string;
  size: number;
}

/** What a pointer's text names, or null when it isn't one. */
export function parsePointer(text: string): LfsPointer | null {
  if (!/^version https:\/\/(git-lfs|hawser)\.github\.com\/spec\/v1\r?$/m.test(text)) return null;
  const oid = /^oid sha256:([0-9a-f]{64})\r?$/m.exec(text)?.[1];
  const size = /^size (\d+)\r?$/m.exec(text)?.[1];
  return oid && size ? { oid, size: Number(size) } : null;
}

/** The file itself: a download, from the UI API. */
export const lfsURL = (r: { owner: string; repo: string }, oid: string, path: string): string =>
  `/api/ui/repos/${encodeURIComponent(r.owner)}/${encodeURIComponent(r.repo)}/lfs/${oid}/content?${new URLSearchParams({ name: path.split("/").pop() ?? "" })}`;
