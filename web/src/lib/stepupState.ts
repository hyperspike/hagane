// The step-up the API last asked for (lib/stepup.ts), for StepUpDialog.vue.
import { reactive } from "vue";
import { api } from "@/api/client";
import { stepUpTarget, stepUpURL } from "./stepup";

export const stepUp = reactive({
  /** Where to sign in again, with return_to; undefined when nothing asks. */
  url: undefined as string | undefined,
  detail: undefined as string | undefined,
});

export function dismissStepUp(): void {
  stepUp.url = undefined;
  stepUp.detail = undefined;
}

api.use({
  async onResponse({ response }) {
    if (response.status !== 403 || !response.headers.get("Content-Type")?.includes("json")) return undefined;
    const body = (await response.clone().json().catch(() => undefined)) as { code?: string; sign_in?: string; detail?: string } | undefined;
    const target = stepUpTarget(body);
    if (target) {
      stepUp.url = stepUpURL(target, window.location.pathname + window.location.search + window.location.hash);
      stepUp.detail = body?.detail;
    }
    return undefined;
  },
});
