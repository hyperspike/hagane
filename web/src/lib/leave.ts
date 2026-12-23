// Asks before leaving a page with work that isn't saved, by a link or by
// closing the tab.
import { onBeforeUnmount } from "vue";
import { onBeforeRouteLeave } from "vue-router";

export function guardLeaving(dirty: () => boolean, without = "committing"): void {
  const unload = (e: BeforeUnloadEvent) => {
    if (dirty()) e.preventDefault();
  };
  window.addEventListener("beforeunload", unload);
  onBeforeUnmount(() => window.removeEventListener("beforeunload", unload));
  onBeforeRouteLeave(() => !dirty() || confirm(`Leave without ${without}? Your changes will be lost.`));
}
