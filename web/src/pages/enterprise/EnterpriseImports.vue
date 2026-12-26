<script setup lang="ts">
// Enterprise settings › Imports: the connections to other forges, and the
// organizations that may import through each.
import { computed } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { useEnterprise } from "@/lib/enterprise";
import { expiresSoon } from "@/lib/imports";
import { call, useLoad } from "@/lib/load";

const { slug, can } = useEnterprise();
const write = computed(() => can("enterprise.imports.write"));
const list = useLoad(slug, () => call(api.GET("/enterprises/{enterprise}/import-connections", { params: { path: { enterprise: slug.value } } })));
const link = (id: string) => ({ name: "enterprise-import", params: { enterprise: slug.value, id } });
</script>

<template>
  <div class="stack">
    <div class="head">
      <div>
        <h2 class="h">Imports</h2>
        <p class="secondary small intro">
          Connections to GitHub, GitLab, Gitea and Forgejo that organizations import repositories through. Whoever owns an organization you give one to can import whatever it can read.
        </p>
      </div>
      <RouterLink :to="{ name: 'enterprise-import-people', params: { enterprise: slug } }" class="btn"><Icon name="people" />Imported people</RouterLink>
      <RouterLink v-if="write" :to="{ name: 'enterprise-import-new', params: { enterprise: slug } }" class="btn btn-primary"><Icon name="plus" />Connect a forge</RouterLink>
    </div>
    <section class="box" aria-labelledby="ic-h">
      <h3 id="ic-h" class="box-header hh">Connections</h3>
      <ErrorState v-if="list.error" :error="list.error" />
      <Loading v-else-if="!list.data" />
      <p v-else-if="!list.data.items.length" class="box-empty">None yet.</p>
      <ul v-else class="list">
        <li v-for="c in list.data.items" :key="c.id" class="item">
          <Icon :name="c.kind === 'github' ? 'mark-github' : 'repo'" class="secondary" />
          <div class="grow">
            <p>
              <RouterLink :to="link(c.id)" class="strong">{{ c.name }}</RouterLink>{{ " " }}<span class="tag tag-outline">{{ c.auth === "app" ? "App" : c.auth === "oauth" ? "OAuth" : "Token" }}</span>
            </p>
            <p class="small secondary">
              {{ c.account }} on {{ c.host.replace("https://", "") }}<template v-if="c.last_used_at">, last used <RelTime :at="c.last_used_at" /></template>
            </p>
            <p class="small secondary">{{ c.orgs.length ? `For ${c.orgs.join(", ")}` : "No organization may use it yet." }}</p>
            <p v-if="c.problem" class="small text-danger"><Icon name="alert" :size="12" /> {{ c.problem }}</p>
            <p v-else-if="expiresSoon(c.expires_at)" class="small text-attention"><Icon name="alert" :size="12" /> Its token expires <RelTime :at="c.expires_at!" />.</p>
          </div>
        </li>
      </ul>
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

.head .btn {
  flex: none;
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

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.item {
  display: flex;
  align-items: flex-start;
  gap: var(--space-3);
  padding: var(--space-3) var(--space-4);
}

.item + .item {
  border-top: var(--border-width) solid var(--color-border-subtle);
}

.item p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}
</style>
