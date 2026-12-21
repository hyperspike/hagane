// Setting and removing avatars: the file goes up as it is, and the server
// decodes it, crops it square and stores its own 256x256 PNG.
import { api } from "@/api/client";
import { call } from "./load";

export type AvatarTarget = { kind: "user" } | { kind: "org"; org: string };

export const ACCEPT = "image/png,image/jpeg,image/gif,image/webp";
export const MAX_BYTES = 5 << 20;

// The spec's binary body types as a string; the bytes go as they are.
const raw = { bodySerializer: (b: unknown) => b as BodyInit, headers: { "Content-Type": "application/octet-stream" } };

export async function setAvatar(t: AvatarTarget, file: Blob): Promise<string> {
  const body = file as unknown as string;
  const r =
    t.kind === "user"
      ? await call(api.PUT("/user/avatar", { body, ...raw }))
      : await call(api.PUT("/orgs/{org}/avatar", { params: { path: { org: t.org } }, body, ...raw }));
  return r.avatar_url;
}

export async function removeAvatar(t: AvatarTarget): Promise<void> {
  const r =
    t.kind === "user"
      ? await api.DELETE("/user/avatar")
      : await api.DELETE("/orgs/{org}/avatar", { params: { path: { org: t.org } } });
  if (!r.response.ok) await call(Promise.resolve({ error: r.error ?? {}, response: r.response }));
}

/** o with avatar_url set to url, or without one. */
export function withAvatar<T extends { avatar_url?: string }>(o: T, url: string | undefined): T {
  const { avatar_url: _, ...rest } = o;
  return (url ? { ...rest, avatar_url: url } : rest) as T;
}
