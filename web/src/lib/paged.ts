// A cursor-paged list: the first page loads when the key changes, and
// more() appends the next one.
import { reactive, watch, type WatchSource } from "vue";
import { ApiError } from "./load";

export interface Page<T> {
  items: T[];
  next_cursor?: string | null;
}

export interface Paged<T> {
  items: T[];
  error: ApiError | undefined;
  loading: boolean;
  loadingMore: boolean;
  next: string | undefined;
  more: () => Promise<void>;
}

export function usePaged<T>(source: WatchSource<unknown>, fetch: (cursor?: string) => Promise<Page<T>>): Paged<T> {
  let seq = 0;
  const state = reactive({
    items: [],
    error: undefined,
    loading: true,
    loadingMore: false,
    next: undefined,
    more: async () => {
      if (!state.next || state.loadingMore) return;
      const mine = seq;
      state.loadingMore = true;
      try {
        const p = await fetch(state.next);
        if (mine !== seq) return;
        state.items.push(...p.items);
        state.next = p.next_cursor ?? undefined;
      } catch (e) {
        if (mine === seq) state.error = asError(e);
      } finally {
        if (mine === seq) state.loadingMore = false;
      }
    },
  }) as Paged<T>;
  watch(
    source,
    async () => {
      const mine = ++seq;
      Object.assign(state, { items: [], error: undefined, loading: true, loadingMore: false, next: undefined });
      try {
        const p = await fetch();
        if (mine !== seq) return;
        state.items = p.items;
        state.next = p.next_cursor ?? undefined;
      } catch (e) {
        if (mine === seq) state.error = asError(e);
      } finally {
        if (mine === seq) state.loading = false;
      }
    },
    { immediate: true },
  );
  return state;
}

const asError = (e: unknown) => (e instanceof ApiError ? e : new ApiError(0, { title: "Error", detail: String(e) }));
