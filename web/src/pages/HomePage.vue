<script setup lang="ts">
// Until GET /user/repos and /user/orgs exist there is no dashboard to
// show; this page goes to an org or repo by name.
import { ref } from "vue";
import { useRouter } from "vue-router";
import Icon from "@/components/Icon.vue";

const router = useRouter();
const target = ref("");

function go() {
  const parts = target.value.trim().replace(/^\/+|\/+$/g, "").split("/").filter(Boolean);
  if (parts.length === 1) void router.push({ name: "owner", params: { owner: parts[0]! } });
  else if (parts.length === 2) void router.push({ name: "repo", params: { owner: parts[0]!, repo: parts[1]! } });
}
</script>

<template>
  <div class="container page home">
    <h1 class="h">Hagane</h1>
    <form class="go" role="search" @submit.prevent="go">
      <label for="go-input" class="secondary">Go to an organization or repository</label>
      <div class="row">
        <input id="go-input" v-model="target" class="input field" type="text" placeholder="org or org/repo" autocomplete="off" spellcheck="false" />
        <button type="submit" class="btn btn-primary"><Icon name="arrow-left" class="flip" />Go</button>
      </div>
    </form>
  </div>
</template>

<style scoped>
.home {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: var(--space-6);
  padding-top: 15vh;
}

.h {
  font-size: var(--font-size-h1);
  line-height: var(--line-height-h1);
}

.go {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  width: min(440px, 100%);
}

.field {
  flex: 1;
}

.row {
  flex-wrap: nowrap;
}

.flip {
  transform: scaleX(-1);
}
</style>
