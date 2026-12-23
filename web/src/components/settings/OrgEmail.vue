<script setup lang="ts">
// Org settings › General: what the org's notification emails say.
import { ref } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";

const props = defineProps<{ org: string }>();
type Content = components["schemas"]["OrgEmailSettings"]["content"];
const params = () => ({ params: { path: { org: props.org } } });
const choice = ref<Content>("link");
const saved = useLoad(
  () => props.org,
  async () => {
    const s = await call(api.GET("/orgs/{org}/email", params()));
    choice.value = s.content;
    return s;
  },
);
const form = ref({ busy: false, error: "", done: false });
async function save() {
  form.value = { busy: true, error: "", done: false };
  try {
    saved.data = await call(api.PUT("/orgs/{org}/email", { ...params(), body: { content: choice.value } }));
    form.value.done = true;
  } catch (e) {
    form.value.error = failure(e);
  } finally {
    form.value.busy = false;
  }
}
</script>

<template>
  <section class="box" aria-labelledby="oe-h">
    <h2 id="oe-h" class="box-header h">Notification emails</h2>
    <ErrorState v-if="saved.error" :error="saved.error" />
    <form v-else-if="saved.data" @submit.prevent="save">
      <fieldset class="pad stack-sm plain" :disabled="form.busy">
        <legend class="sr-only">What they say</legend>
        <label class="choice">
          <input v-model="choice" type="radio" name="oe-content" value="link" />
          <span>Only a link<span class="help small secondary">Who did something, in which issue or pull request, and why you were told.</span></span>
        </label>
        <label class="choice">
          <input v-model="choice" type="radio" name="oe-content" value="full" />
          <span>The title and the text too<span class="help small secondary">They leave Hagane for people's mailboxes, and stay there if they lose access. A confidential issue's email is always only a link.</span></span>
        </label>
        <div class="form-actions">
          <button type="submit" class="btn btn-primary" :disabled="choice === saved.data.content">Save</button>
          <span v-if="form.done" class="small text-success" role="status">Saved.</span>
        </div>
        <p v-if="form.error" class="text-danger" role="alert">{{ form.error }}</p>
      </fieldset>
    </form>
  </section>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.pad {
  padding: var(--space-4);
}

.plain {
  margin: 0;
  border: 0;
  min-width: 0;
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.stack-sm p {
  margin: 0;
}

.choice {
  display: flex;
  align-items: baseline;
  gap: var(--space-2);
  font-weight: normal;
}

.help {
  display: block;
}
</style>
