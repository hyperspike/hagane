// How many approval requests wait on you: the header shows it, the
// approvals page refreshes it after deciding one.
import { ref } from "vue";
import { api } from "@/api/client";
import { call } from "@/lib/load";
import { session } from "@/lib/session";

export const pending = ref<{ count: number; more: boolean }>({ count: 0, more: false });

let last = 0;
/** Read it again, at most every 15s unless forced. */
export async function refreshPending(force = false) {
  if (session.user?.kind !== "user") return void (pending.value = { count: 0, more: false });
  if (!force && Date.now() - last < 15_000) return;
  last = Date.now();
  try {
    const p = await call(api.GET("/user/approvals", { params: { query: { state: "pending", limit: 100 } } }));
    pending.value = { count: p.items.length, more: !!p.next_cursor };
  } catch {
    // Not worth an error in the header.
  }
}
