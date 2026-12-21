// The signed-in caller's orgs (GET /user/orgs), every page of them: the
// home page and the new-repository form want them all, and few callers are
// in more than a handful.
import { api } from "@/api/client";
import type { Organization } from "@/api/types";
import { call } from "./load";

export async function myOrgs(): Promise<Organization[]> {
  const out: Organization[] = [];
  let cursor: string | undefined;
  for (let i = 0; i < 20; i++) {
    const p = await call(api.GET("/user/orgs", { params: { query: { limit: 100, ...(cursor ? { cursor } : {}) } } }));
    out.push(...p.items);
    cursor = p.next_cursor ?? undefined;
    if (!cursor) break;
  }
  return out;
}
