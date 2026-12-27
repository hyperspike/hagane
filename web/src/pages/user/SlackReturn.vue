<script setup lang="ts">
// Where Slack sends an installer back to (installed), and where /hagane
// login's link goes (link): each finishes with what the URL carries (D12).
import { onMounted, ref } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import { call } from "@/lib/load";
import { failure } from "@/lib/mutate";

const props = defineProps<{ kind: "installed" | "link" }>();
const route = useRoute();
const router = useRouter();
const status = ref("Working…");
const error = ref("");
onMounted(async () => {
  const q = (k: string) => (typeof route.query[k] === "string" ? (route.query[k] as string) : "");
  try {
    if (props.kind === "installed") {
      const state = q("state");
      const org = state.split(".")[0] ?? "";
      if (q("error")) throw new Error("Slack didn't install the app: " + q("error"));
      await call(api.POST("/orgs/{org}/integrations/slack/install/finish", { params: { path: { org } }, body: { code: q("code"), state } }));
      await router.replace({ name: "org-slack", params: { org } });
    } else {
      const r = await call(api.POST("/user/slack-links", { body: { state: q("state") } }));
      status.value = `Your Slack user in ${r.team_name || "the workspace"} is linked to your account. /hagane now answers you with what you can read.`;
    }
  } catch (e) {
    error.value = failure(e);
  }
});
</script>

<template>
  <section class="box" aria-labelledby="sr-h">
    <header class="box-header"><h2 id="sr-h" class="h-section">Slack</h2></header>
    <p v-if="error" class="box-row text-danger" role="alert">{{ error }}</p>
    <p v-else class="box-row" role="status">{{ status }}</p>
  </section>
</template>
