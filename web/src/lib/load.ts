// Loading API data into a page: call() turns an openapi-fetch result into
// data or a thrown ApiError; useLoad() reruns a loader when its inputs
// change and drops answers that arrive after a newer request.
import { reactive, watch, type WatchSource } from "vue";
import type { Problem } from "@/api/types";

export class ApiError extends Error {
  constructor(
    readonly status: number,
    readonly problem: Partial<Problem> | undefined,
  ) {
    super(problem?.detail ?? problem?.title ?? `HTTP ${status}`);
  }
}

export async function call<T>(p: Promise<{ data?: T; error?: unknown; response: Response }>): Promise<T> {
  let r;
  try {
    r = await p;
  } catch (e) {
    throw new ApiError(0, { title: "Network error", detail: String(e) });
  }
  if (r.error !== undefined || r.data === undefined) {
    throw new ApiError(r.response.status, r.error as Partial<Problem> | undefined);
  }
  return r.data;
}

export interface Loaded<T> {
  data: T | undefined;
  error: ApiError | undefined;
  loading: boolean;
}

export function useLoad<T>(source: WatchSource<unknown>, load: () => Promise<T>): Loaded<T> {
  const state = reactive({ data: undefined, error: undefined, loading: true }) as Loaded<T>;
  let seq = 0;
  watch(
    source,
    async () => {
      const mine = ++seq;
      state.loading = true;
      state.error = undefined;
      try {
        const data = await load();
        if (mine === seq) state.data = data;
      } catch (e) {
        if (mine !== seq) return;
        state.data = undefined;
        state.error = e instanceof ApiError ? e : new ApiError(0, { title: "Error", detail: String(e) });
      } finally {
        if (mine === seq) state.loading = false;
      }
    },
    { immediate: true },
  );
  return state;
}
