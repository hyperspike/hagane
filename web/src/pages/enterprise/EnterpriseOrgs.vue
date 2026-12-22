<script setup lang="ts">
// Enterprise settings › Organizations: start one, and bring back one that
// was deleted, with its repositories, until its retention runs out.
import { ref } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { useEnterprise } from "@/lib/enterprise";
import { newOrgLink, ownerLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";

const { slug, can } = useEnterprise();
const round = ref(0);
const deleted = useLoad(
  () => `${slug.value}#${round.value}`,
  () => (can("enterprise.orgs.restore") ? call(api.GET("/enterprises/{enterprise}/deleted-orgs", { params: { path: { enterprise: slug.value } } })) : Promise.resolve(null)),
);
const busy = ref("");
const error = ref("");
const restored = ref<string[]>([]);
async function restore(login: string) {
  if (!confirm(`Restore ${login}, with the repositories deleted with it? Their tokens stay revoked.`)) return;
  busy.value = login;
  error.value = "";
  try {
    await done(api.POST("/enterprises/{enterprise}/deleted-orgs/{deleted_org}/restore", { params: { path: { enterprise: slug.value, deleted_org: login } } }));
    restored.value.push(login);
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = "";
  }
}
</script>

<template>
  <div class="stack">
    <div class="head">
      <div>
        <h2 class="h">Organizations</h2>
        <p class="secondary small intro">Organizations hold the enterprise's repositories, teams, bots and agents.</p>
      </div>
      <RouterLink v-if="can('enterprise.orgs.create')" :to="newOrgLink" class="btn btn-primary"><Icon name="plus" />New organization</RouterLink>
    </div>

    <p v-for="l in restored" :key="l" class="box flash" role="status">
      <Icon name="check" class="text-success" />{{ " " }}<RouterLink :to="ownerLink(l)">{{ l }}</RouterLink> is back.
    </p>

    <section v-if="can('enterprise.orgs.restore')" class="box" aria-labelledby="eo-del-h">
      <h3 id="eo-del-h" class="box-header hh">Deleted organizations</h3>
      <ErrorState v-if="deleted.error" :error="deleted.error" />
      <Loading v-else-if="!deleted.data" />
      <p v-else-if="!deleted.data.items.length" class="box-empty">None waiting to be purged.</p>
      <ul v-else class="list">
        <li v-for="o in deleted.data.items" :key="o.login" class="row">
          <div class="grow">
            <p class="strong">{{ o.name || o.login }} <span v-if="o.name" class="secondary mono small">{{ o.login }}</span></p>
            <p class="small secondary">
              Deleted <RelTime :at="o.deleted_at" /> with {{ o.repos }} {{ o.repos === 1 ? "repository" : "repositories" }}; restorable until
              <RelTime :at="o.purge_after" />.
            </p>
          </div>
          <button type="button" class="btn" :disabled="!!busy" :aria-label="`Restore ${o.login}`" @click="restore(o.login)"><Icon name="undo" />Restore</button>
        </li>
      </ul>
      <p v-if="error" class="pad text-danger" role="alert">{{ error }}</p>
    </section>
  </div>
</template>

<style scoped>
.head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: var(--space-3);
}

.h {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro {
  margin: var(--space-1) 0 0;
}

.hh {
  margin: 0;
  font-size: var(--font-size-base);
}

.flash {
  margin: 0;
  padding: var(--space-2) var(--space-3);
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.row {
  display: flex;
  align-items: center;
  gap: var(--space-3);
  padding: var(--space-3) var(--space-4);
}

.row + .row {
  border-top: var(--border-width) solid var(--color-border-subtle);
}

.row p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}

.pad {
  margin: 0;
  padding: var(--space-2) var(--space-4);
}
</style>
