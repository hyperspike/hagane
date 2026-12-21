<script setup lang="ts">
// Archive or unarchive, transfer to another org, delete.
import { computed, ref } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import type { Transfer } from "@/api/types";
import { ownerLink } from "@/lib/links";
import { call } from "@/lib/load";
import { failure, updateRepo } from "@/lib/mutate";
import { useRepo } from "@/lib/repo";

const props = defineProps<{ canArchive: boolean; canTransfer: boolean; canDelete: boolean }>();
const { ref: repoRef, repo } = useRepo();
const router = useRouter();
const busy = ref("");
const error = ref("");
const archived = computed(() => !!repo.data?.archived);

async function toggleArchive() {
  busy.value = "archive";
  error.value = "";
  try {
    const next = await updateRepo(repoRef.value, { archived: !archived.value });
    repo.data = { ...next, viewer_permissions: repo.data?.viewer_permissions ?? [] };
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = "";
  }
}

const newOwner = ref("");
const transfer = ref<Transfer>();
async function startTransfer() {
  busy.value = "transfer";
  error.value = "";
  try {
    transfer.value = await call(api.POST("/repos/{owner}/{repo}/transfer", { params: { path: repoRef.value }, body: { new_owner: newOwner.value.trim() } }));
    if (transfer.value.state === "completed") await router.push({ name: "settings", params: { owner: transfer.value.to.login, repo: transfer.value.name } });
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = "";
  }
}
async function cancelTransfer() {
  busy.value = "transfer";
  const r = await api.DELETE("/repos/{owner}/{repo}/transfer", { params: { path: repoRef.value } });
  busy.value = "";
  if (r.response.ok) transfer.value = undefined;
  else error.value = failure(await call(Promise.resolve(r)).catch((e: unknown) => e));
}

const confirm = ref("");
const fullName = computed(() => `${repoRef.value.owner}/${repoRef.value.repo}`);
async function remove() {
  busy.value = "delete";
  error.value = "";
  const r = await api.DELETE("/repos/{owner}/{repo}", { params: { path: repoRef.value } });
  busy.value = "";
  if (r.response.ok) await router.push(ownerLink(repoRef.value.owner));
  else error.value = failure(await call(Promise.resolve(r)).catch((e: unknown) => e));
}
const shown = computed(() => props.canArchive || props.canTransfer || props.canDelete);
</script>

<template>
  <section v-if="shown" class="box danger-zone" aria-labelledby="danger-h">
    <header class="box-header"><h2 id="danger-h" class="h-section text-danger">Danger zone</h2></header>
    <p v-if="error" class="box-row text-danger" role="alert">{{ error }}</p>
    <div v-if="canArchive" class="box-row">
      <div>
        <div class="strong">{{ archived ? "Unarchive this repository" : "Archive this repository" }}</div>
        <div class="muted small">{{ archived ? "It becomes writable again." : "It becomes read-only: no pushes, no changes." }}</div>
      </div>
      <button type="button" class="btn" :disabled="!!busy" @click="toggleArchive">{{ archived ? "Unarchive" : "Archive" }}</button>
    </div>
    <div v-if="canTransfer" class="box-row">
      <div>
        <div class="strong">Transfer to another organization</div>
        <div class="muted small">An org of this enterprise. Its owners accept it, unless you are one; until then, no one can push.</div>
      </div>
      <form v-if="!transfer || transfer.state !== 'pending'" class="field-row" @submit.prevent="startTransfer">
        <label for="t-owner" class="sr-only">New owner</label>
        <input id="t-owner" v-model="newOwner" class="input" placeholder="Organization" required autocomplete="off" spellcheck="false" />
        <button type="submit" class="btn" :disabled="!!busy || !newOwner.trim()">Transfer</button>
      </form>
      <div v-else class="field-row" role="status">
        <span>Offered to <span class="strong">{{ transfer.to.login }}</span>, waiting for its owners.</span>
        <button type="button" class="btn" :disabled="!!busy" @click="cancelTransfer">Cancel transfer</button>
      </div>
    </div>
    <div v-if="canDelete" class="box-row">
      <div>
        <div class="strong">Delete this repository</div>
        <div class="muted small">It can be restored until the enterprise's retention period ends; a legal hold keeps it longer.</div>
      </div>
      <form class="field-row" @submit.prevent="remove">
        <label for="d-confirm" class="sr-only">Type {{ fullName }} to confirm</label>
        <input id="d-confirm" v-model="confirm" class="input" :placeholder="`Type ${fullName}`" autocomplete="off" spellcheck="false" />
        <button type="submit" class="btn btn-danger" :disabled="!!busy || confirm !== fullName">Delete</button>
      </form>
    </div>
  </section>
</template>
