// The repo a page is under: RepoLayout loads it once and provides it to
// the page components.
import { inject, provide, type ComputedRef, type InjectionKey } from "vue";
import type { Repository } from "@/api/types";
import type { RepoRef } from "./links";
import type { Loaded } from "./load";

export interface RepoContext {
  ref: ComputedRef<RepoRef>;
  repo: Loaded<Repository>;
}

const key: InjectionKey<RepoContext> = Symbol("repo");

export const provideRepo = (ctx: RepoContext) => provide(key, ctx);

export function useRepo(): RepoContext {
  const ctx = inject(key);
  if (!ctx) throw new Error("useRepo outside RepoLayout");
  return ctx;
}

/** A ref as shown in the ref selector: a full commit id is shortened. */
export const refLabel = (ref: string) => (/^[0-9a-f]{40}([0-9a-f]{24})?$/.test(ref) ? ref.slice(0, 10) : ref);
