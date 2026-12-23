// An agent's approval request in words: what it asks to do, and where.
import type { Approval } from "@/api/types";
import { shortDigest } from "./packages.ts";

export interface Described {
  /** "Delete the branch ap-probe". */
  what: string;
  /** "acme/widgets", or the org, when the path names one. */
  where: string;
  /** The page it's about, when there is one. */
  href?: string;
}

const versionPage = (base: string, image: string, digest: string) =>
  `${base}/packages/versions/${encodeURIComponent(digest)}${image ? `?image=${encodeURIComponent(image)}` : ""}`;
const dec = (s: string) => decodeURIComponent(s);
const str = (b: Approval["body"], k: string) => (b && typeof b[k] === "string" ? (b[k] as string) : "");

export function describe(a: Approval): Described {
  const path = a.path.replace(/^\/api\/v1/, "").split("?")[0]!;
  const repo = path.match(/^\/repos\/([^/]+)\/([^/]+)/);
  const where = repo ? `${dec(repo[1]!)}/${dec(repo[2]!)}` : (path.match(/^\/orgs\/([^/]+)/)?.[1] ?? "");
  const base = repo ? `/${where}` : where ? `/${where}` : "";
  const pull = path.match(/\/pulls\/(\d+)/)?.[1];
  const branch = path.match(/\/branches\/(.+?)(?:\/rename)?$/)?.[1];
  const query = new URLSearchParams(a.path.split("?")[1] ?? "");
  const image = query.get("image") ?? "";
  const pkg = [where.toLowerCase(), image].filter(Boolean).join("/");
  const pkgPage = `${base}/packages/versions${image ? `?image=${encodeURIComponent(image)}` : ""}`;
  switch (a.operation) {
    case "setPackageTag":
      return { what: `Tag ${shortDigest(str(a.body, "digest"))} of ${pkg} as ${dec(path.match(/\/tags\/([^/]+)$/)?.[1] ?? "")}`, where, href: versionPage(base, image, str(a.body, "digest")) };
    case "deletePackageTag":
      return { what: `Delete the tag ${dec(path.match(/\/tags\/([^/]+)$/)?.[1] ?? "")} of ${pkg}`, where, href: pkgPage };
    case "deletePackageVersion": {
      const digest = dec(path.match(/\/versions\/([^/]+)$/)?.[1] ?? "");
      return { what: `Delete the version ${shortDigest(digest)} of ${pkg}`, where, href: versionPage(base, image, digest) };
    }
    case "deletePackage":
      return { what: `Delete the package ${pkg}, all its versions`, where, href: pkgPage };
    case "setPackageSettings":
      return { what: "Change which package tags are immutable", where, href: `${base}/settings` };
    case "mergePull":
      return { what: `Merge pull request #${pull}${str(a.body, "merge_method") ? ` (${str(a.body, "merge_method").replace("_", "-")})` : ""}`, where, href: `${base}/pulls/${pull}` };
    case "enqueuePull":
      return { what: `Add pull request #${pull} to the merge queue`, where, href: `${base}/pulls/${pull}` };
    case "deleteBranch":
      return { what: `Delete the branch ${dec(branch ?? "")}`, where, href: `${base}/branches` };
    case "renameBranch":
      return { what: `Rename the branch ${dec(branch ?? "")} to ${str(a.body, "new_name")}`, where, href: `${base}/branches` };
    case "createRelease":
      return { what: `${a.body?.draft ? "Draft" : "Publish"} the release ${str(a.body, "tag")}`, where, href: `${base}/releases` };
    case "updateRelease":
      return { what: a.body?.draft === false ? "Publish a draft release" : "Change a release", where, href: `${base}/releases` };
    case "deleteRelease":
      return { what: "Delete a release and its files", where, href: `${base}/releases` };
    case "deleteReleaseAsset":
      return { what: "Delete a release's file", where, href: `${base}/releases` };
    case "createOrgRepository":
      return { what: `Create the repository ${str(a.body, "name")}`, where, href: base };
    case "updateRepository": {
      const keys = a.body ? Object.keys(a.body) : [];
      return { what: keys.length ? `Change the repository's ${keys.join(", ").replace(/_/g, " ")}` : "Change the repository", where, href: base };
    }
  }
  return { what: `${a.method} ${path}`, where, ...(base ? { href: base } : {}) };
}
