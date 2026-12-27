// The maintenance mode the server last said, kept for the banner and the
// composers: every API answer's Hagane-Maintenance header is watched, and
// GET /meta is read when it appears or changes.
import { reactive } from "vue";
import { api } from "@/api/client";
import { headerMode, type Maintenance } from "./maintenance";

export const maintenance = reactive<Maintenance>({ mode: "off" });

let seen: Maintenance["mode"] = "off";

async function follow(mode: Maintenance["mode"]): Promise<void> {
  if (mode === "off") {
    Object.assign(maintenance, { mode: "off", source: undefined, reason: undefined, started_at: undefined, drain_until: undefined, until: undefined });
    return;
  }
  const r = await api.GET("/meta");
  // Whatever /meta says, the header's mode is the latest word.
  Object.assign(maintenance, { ...(r.data?.maintenance ?? {}), mode });
}

api.use({
  onResponse({ response }) {
    const mode = headerMode(response.headers.get("Hagane-Maintenance"));
    if (mode !== seen) {
      seen = mode;
      void follow(mode);
    }
    return undefined;
  },
});
