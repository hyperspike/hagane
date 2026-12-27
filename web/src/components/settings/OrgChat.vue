<script setup lang="ts">
// Org settings › General: whether the org has chat, and what of it. On by default; off
// hides its threads and stops new messages, and deletes nothing.
import { ref } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";

const props = defineProps<{ org: string }>();
const params = () => ({ params: { path: { org: props.org } } });
const on = ref(true);
const outside = ref(false);
const privateTasks = ref(true);
const saved = useLoad(
  () => props.org,
  async () => {
    const s = await call(api.GET("/orgs/{org}/chat", params()));
    on.value = s.enabled;
    outside.value = !!s.outside_collaborators_direct;
    privateTasks.value = s.private_channel_tasks !== false;
    return s;
  },
);
const form = ref({ busy: false, error: "", done: false });
async function save() {
  form.value = { busy: true, error: "", done: false };
  try {
    saved.data = await call(api.PUT("/orgs/{org}/chat", { ...params(), body: { enabled: on.value, outside_collaborators_direct: outside.value, private_channel_tasks: privateTasks.value } }));
    form.value.done = true;
  } catch (e) {
    form.value.error = failure(e);
  } finally {
    form.value.busy = false;
  }
}
</script>

<template>
  <section class="box" aria-labelledby="oc-h">
    <h2 id="oc-h" class="box-header h">Chat</h2>
    <ErrorState v-if="saved.error" :error="saved.error" />
    <form v-else-if="saved.data" @submit.prevent="save">
      <fieldset class="pad stack-sm plain" :disabled="form.busy">
        <legend class="sr-only">Whether the organization has chat</legend>
        <label class="choice">
          <input v-model="on" type="checkbox" />
          <span>Chat in issues and pull requests<span class="help small secondary">Turned off, threads are hidden and take no messages. Nothing is deleted, and retention and legal holds still apply.</span></span>
        </label>
        <label class="choice">
          <input v-model="outside" type="checkbox" />
          <span
            >Outside collaborators may message directly<span class="help small secondary"
              >Collaborators on the organization's repositories who aren't members take part in direct conversations. Off, they can't, and lose those they had.</span
            ></span
          >
        </label>
        <label class="choice">
          <input v-model="privateTasks" type="checkbox" />
          <span
            >Agents may be asked in private channels<span class="help small secondary"
              >Naming an agent in a private channel starts a task on its repository, with the channel's last messages as its prompt: whoever reads the repository's agent tasks reads them, in the channel or not.</span
            ></span
          >
        </label>
        <div class="form-actions">
          <button type="submit" class="btn btn-primary" :disabled="on === saved.data.enabled && outside === !!saved.data.outside_collaborators_direct && privateTasks === (saved.data.private_channel_tasks !== false)">Save</button>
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
