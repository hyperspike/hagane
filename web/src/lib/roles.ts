// Role names to choose from: the built-in ones, then the enterprise's own.
import { ref, type Ref } from "vue";
import { api } from "@/api/client";
import { call } from "@/lib/load";
import { session } from "@/lib/session";

const BUILTIN = { repo: ["read", "write", "maintain", "admin"], org: ["member", "owner"] } as const;

export function useRoleNames(level: "repo" | "org"): Ref<string[]> {
  const names = ref<string[]>([...BUILTIN[level]]);
  const enterprise = session.user?.enterprise;
  if (enterprise)
    void call(api.GET("/enterprises/{enterprise}/roles", { params: { path: { enterprise }, query: { level, limit: 100 } } }))
      .then((p) => (names.value = [...BUILTIN[level], ...p.items.filter((r) => !r.builtin).map((r) => r.name)]))
      .catch(() => {});
  return names;
}
