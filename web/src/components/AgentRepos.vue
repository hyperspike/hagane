<script setup lang="ts">
// Rows of repository and role for an agent: what it may work on. It holds
// each role only as far as its human does.
import type { AgentRepository } from "@/api/types";
import { useRoleNames } from "@/lib/roles";

const rows = defineModel<AgentRepository[]>({ required: true });
const roles = useRoleNames("repo");
const add = () => (rows.value = [...rows.value, { repository: "", role: "write" }]);
const drop = (i: number) => (rows.value = rows.value.filter((_, j) => j !== i));
</script>

<template>
  <div class="stack-xs">
    <div v-for="(r, i) in rows" :key="i" class="field-row">
      <label :for="`ar-repo-${i}`" class="sr-only">Repository {{ i + 1 }}</label>
      <input :id="`ar-repo-${i}`" v-model="r.repository" class="input mono grow" placeholder="Repository name" autocomplete="off" spellcheck="false" />
      <label :for="`ar-role-${i}`" class="sr-only">Role on repository {{ i + 1 }}</label>
      <select :id="`ar-role-${i}`" v-model="r.role" class="input">
        <option v-for="x in roles" :key="x" :value="x">{{ x }}</option>
      </select>
      <button type="button" class="btn btn-small" :aria-label="`Remove repository ${i + 1}`" @click="drop(i)">Remove</button>
    </div>
    <p><button type="button" class="btn btn-small" @click="add">Add a repository</button></p>
  </div>
</template>

<style scoped>
.stack-xs {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.stack-xs p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}
</style>
