// The cell's licence, read once a session and every hour after, for the
// banner and the enterprise's licence page.
import { ref } from "vue";
import { api } from "@/api/client";
import { call } from "@/lib/load";
import type { Licence } from "@/lib/licence";

const cache = ref<{ enterprise: string; at: number; licence: Licence } | null>(null);

/** The licence, read at most hourly; null when it can't be read. */
export async function loadLicence(enterprise: string, fresh = false): Promise<Licence | null> {
  const c = cache.value;
  if (!fresh && c && c.enterprise === enterprise && Date.now() - c.at < 3600000) return c.licence;
  try {
    const l = await call(api.GET("/enterprises/{enterprise}/licence", { params: { path: { enterprise } } }));
    cache.value = { enterprise, at: Date.now(), licence: l };
    return l;
  } catch {
    return null;
  }
}
