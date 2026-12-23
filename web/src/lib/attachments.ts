// Files for a text of the repo's: uploaded, then linked from the text by
// the Markdown the server answers with.
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import type { RepoRef } from "./links";
import { call } from "./load";
import { callSettled } from "./mutate";

export type Limits = components["schemas"]["AttachmentLimits"];
const raw = { bodySerializer: (b: unknown) => b as BodyInit, headers: { "Content-Type": "application/octet-stream" } };

let limits: Promise<Limits> | undefined;
/** The forge's limits, asked for once: they are the same for every repo. */
export function attachmentLimits(repo: RepoRef): Promise<Limits> {
  limits ??= call(api.GET("/repos/{owner}/{repo}/attachments", { params: { path: repo } })).catch((e: unknown) => {
    limits = undefined;
    throw e;
  });
  return limits;
}

/** Uploads f and answers the Markdown that links to it. */
export async function upload(repo: RepoRef, f: File): Promise<string> {
  // A pasted picture has no name of its own but this.
  const a = await callSettled(
    api.POST("/repos/{owner}/{repo}/attachments", { params: { path: repo, query: { name: (f.name || "file").slice(-255) } }, body: f as unknown as string, ...raw }),
  );
  return a.markdown;
}
