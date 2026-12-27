// Your saved replies, loaded once per page and shared by every composer;
// the settings page loads them again after a change.
import { ref } from "vue";
import { api } from "@/api/client";
import { call } from "@/lib/load";
import type { SavedReply } from "@/lib/savedReplies";

export const savedReplies = ref<SavedReply[]>();
let loading: Promise<SavedReply[]> | undefined;

export function loadSavedReplies(force = false): Promise<SavedReply[]> {
  if (force || !loading) {
    loading = call(api.GET("/user/saved-replies")).then(
      (r) => (savedReplies.value = r.items),
      (e) => {
        loading = undefined;
        throw e;
      },
    );
  }
  return loading;
}
