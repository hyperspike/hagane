<script setup lang="ts">
// Your settings › Saved replies: text you put into any comment from its
// Saved replies menu. Only you see them; at most 100.
import { ref } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import type { SavedReply } from "@/lib/savedReplies";
import { loadSavedReplies } from "@/lib/savedRepliesLoad";

const list = useLoad(
  () => "saved-replies",
  () => loadSavedReplies(true),
);
const editing = ref<{ id?: string; title: string; body: string }>();
const form = ref({ busy: false, error: "" });

function edit(r?: SavedReply) {
  editing.value = r ? { id: r.id, title: r.title, body: r.body } : { title: "", body: "" };
  form.value.error = "";
}
async function save() {
  const e = editing.value;
  if (!e) return;
  form.value = { busy: true, error: "" };
  try {
    const body = { title: e.title, body: e.body };
    if (e.id) await call(api.PATCH("/user/saved-replies/{reply_id}", { params: { path: { reply_id: e.id } }, body }));
    else await call(api.POST("/user/saved-replies", { body }));
    editing.value = undefined;
    list.data = await loadSavedReplies(true);
  } catch (err) {
    form.value.error = failure(err);
  } finally {
    form.value.busy = false;
  }
}
async function remove(r: SavedReply) {
  form.value = { busy: true, error: "" };
  try {
    await call(api.DELETE("/user/saved-replies/{reply_id}", { params: { path: { reply_id: r.id } } }));
    list.data = await loadSavedReplies(true);
  } catch (err) {
    form.value.error = failure(err);
  } finally {
    form.value.busy = false;
  }
}
</script>

<template>
  <section class="stack">
    <header class="row">
      <div>
        <h2>Saved replies</h2>
        <p class="note">Text you use often, put into any comment from its <strong>Saved replies</strong> menu. Only you see them.</p>
      </div>
      <button v-if="!editing" type="button" class="btn btn-primary" @click="edit()">New saved reply</button>
    </header>
    <form v-if="editing" class="card stack" @submit.prevent="save">
      <label class="field">Title <input v-model="editing.title" class="input" required maxlength="100" /></label>
      <label class="field">Reply <textarea v-model="editing.body" class="input" rows="6" required maxlength="65536" /></label>
      <p v-if="form.error" role="alert" class="text-danger">{{ form.error }}</p>
      <div class="row">
        <button type="submit" class="btn btn-primary" :disabled="form.busy">{{ editing.id ? "Save changes" : "Add saved reply" }}</button>
        <button type="button" class="btn" @click="editing = undefined">Cancel</button>
      </div>
    </form>
    <Loading v-if="list.loading && !list.data" />
    <ErrorState v-else-if="list.error" :error="list.error" />
    <p v-else-if="!list.data?.length && !editing" class="note">You have no saved replies.</p>
    <ul v-else class="replies">
      <li v-for="r in list.data" :key="r.id" class="card">
        <div class="row">
          <strong>{{ r.title }}</strong>
          <span class="actions">
            <button type="button" class="btn btn-small" @click="edit(r)">Edit</button>
            <button type="button" class="btn btn-small btn-danger" :disabled="form.busy" @click="remove(r)">Delete</button>
          </span>
        </div>
        <p class="body note">{{ r.body }}</p>
      </li>
    </ul>
    <p v-if="form.error && !editing" role="alert" class="text-danger">{{ form.error }}</p>
  </section>
</template>

<style scoped>
.row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-2);
}

.replies {
  display: grid;
  gap: var(--space-2);
  margin: 0;
  padding: 0;
  list-style: none;
}

.body {
  margin: var(--space-1) 0 0;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}

.actions {
  display: flex;
  gap: var(--space-1);
}
</style>
