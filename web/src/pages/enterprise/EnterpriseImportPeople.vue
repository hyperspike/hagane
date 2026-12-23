<script setup lang="ts">
// Enterprise settings › Imports › People: who the accounts that imports
// have met are here. By hand, one at a time, or with a CSV, whose changes
// are shown before any is made. Nobody is suggested by login: the same one
// here may be someone else's.
import { computed, onUnmounted, reactive, ref, watch } from "vue";
import { api } from "@/api/client";
import Avatar from "@/components/Avatar.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { useEnterprise } from "@/lib/enterprise";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { batches, changes, fromCSV, toCSV, type Change, type Identity, type Mapping } from "@/lib/people";
import { plural } from "@/lib/format";

const { slug, can } = useEnterprise();
const write = computed(() => can("enterprise.imports.write"));
const params = computed(() => ({ path: { enterprise: slug.value } }));

const filter = reactive({ q: "", mapped: "" as "" | "yes" | "no" });
const page = (cursor?: string, limit = 50) =>
  call(
    api.GET("/enterprises/{enterprise}/import-identities", {
      params: { ...params.value, query: { limit, ...(cursor ? { cursor } : {}), ...(filter.q.trim() ? { q: filter.q.trim() } : {}), ...(filter.mapped ? { mapped: filter.mapped } : {}) } },
    }),
  );
const list = useLoad(
  () => `${slug.value} ${filter.q.trim()} ${filter.mapped}`,
  () => page(),
);
// While what someone wrote is changing hands, the first page is looked at again.
let timer = 0;
watch(
  () => list.data,
  (d) => {
    clearTimeout(timer);
    if (d && d.items.length <= 50 && d.items.some((i) => i.applying)) timer = window.setTimeout(async () => (list.data = await page().catch(() => d)), 3000);
  },
);
onUnmounted(() => clearTimeout(timer));

const busy = ref(false);
const error = ref("");
const said = ref("");
async function run(what: () => Promise<void>) {
  busy.value = true;
  error.value = "";
  said.value = "";
  try {
    await what();
  } catch (e) {
    error.value = e instanceof Error && !("status" in e) ? e.message : failure(e);
  } finally {
    busy.value = false;
  }
}
const more = () =>
  run(async () => {
    const next = await page(list.data?.next_cursor);
    if (list.data) list.data = { ...next, items: [...list.data.items, ...next.items] };
  });

// The changes looked at, from a CSV or one by hand, before they are made.
const plan = ref<{ items: Mapping[]; changes: Change[] }>();
const problems = computed(() => plan.value?.items.filter((m) => m.problem).length ?? 0);
const secret = computed(() => plan.value?.items.filter((m) => m.person && m.confidential_issues).length ?? 0);
watch(slug, () => (plan.value = undefined));

async function check(all: Change[]) {
  const items: Mapping[] = [];
  for (const part of batches(all, 1000)) {
    items.push(...(await call(api.POST("/enterprises/{enterprise}/import-identities/check", { params: params.value, body: { changes: part } }))).items);
  }
  const keep = items.map(changes);
  plan.value = { items: items.filter((_, n) => keep[n]), changes: all.filter((_, n) => keep[n]) };
  if (!plan.value.items.length) {
    plan.value = undefined;
    said.value = "Nothing in it differs from how it is now.";
  }
}
const apply = () =>
  run(async () => {
    const all = plan.value?.changes ?? [];
    for (const part of batches(all, 1000)) {
      await call(api.PATCH("/enterprises/{enterprise}/import-identities", { params: params.value, body: { changes: part } }));
    }
    plan.value = undefined;
    edit.id = "";
    list.data = await page();
    said.value = `${plural(all.length, "account")} changed. What they wrote follows in a moment.`;
  });

const edit = reactive({ id: "", person: "" });
function open(i: Identity) {
  Object.assign(edit, { id: i.id, person: i.person?.login ?? "" });
}
const one = () => run(() => check([{ id: edit.id, person: edit.person.trim() }]));

const download = () =>
  run(async () => {
    const all: Identity[] = [];
    for (let cursor: string | undefined, first = true; first || cursor; first = false) {
      const p = await page(cursor, 100);
      all.push(...p.items);
      cursor = p.next_cursor;
    }
    const url = URL.createObjectURL(new Blob([toCSV(all)], { type: "text/csv" }));
    const a = document.createElement("a");
    a.href = url;
    a.download = `${slug.value}-imported-people.csv`;
    a.click();
    URL.revokeObjectURL(url);
  });
async function upload(e: Event) {
  const input = e.target as HTMLInputElement;
  const f = input.files?.[0];
  if (f) await run(async () => check(fromCSV(await f.text())));
  input.value = "";
}
const host = (h: string) => h.replace("https://", "");
</script>

<template>
  <div class="stack">
    <p class="back">
      <RouterLink :to="{ name: 'enterprise-imports', params: { enterprise: slug } }" class="small"><Icon name="arrow-left" :size="12" /> Imports</RouterLink>
    </p>
    <div>
      <h2 class="h">Imported people</h2>
      <p class="secondary small intro">
        The accounts that imported issues, pull requests and reviews name. Say who each is here, and what they wrote becomes that person's, to edit too. Do it before finishing an import: only then
        are people still assigned to what they were assigned to there. An account with a familiar login may still be someone else's.
      </p>
    </div>
    <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
    <p v-if="said" class="text-success" role="status">{{ said }}</p>

    <section v-if="plan" class="box" aria-labelledby="ip-plan">
      <h3 id="ip-plan" class="box-header hh">{{ plural(plan.items.length, "change") }}</h3>
      <p v-if="problems" class="pad text-danger"><Icon name="alert" :size="12" /> {{ plural(problems, "change") }} can't be made, so none will be until that is put right.</p>
      <p v-if="secret" class="pad text-attention">
        <Icon name="lock" :size="12" /> {{ plural(secret, "account") }} wrote confidential issues or was assigned to them. Whoever is chosen may come to read those.
      </p>
      <ul class="list">
        <li v-for="(m, n) in plan.items" :key="n" class="item">
          <span class="grow">
            <strong>{{ m.login || plan.changes[n]?.id }}</strong
            ><span v-if="m.host" class="tag tag-outline">{{ host(m.host) }}</span> is
            <template v-if="m.problem"
              ><span class="mono">{{ plan.changes[n]?.person || "nobody" }}</span> <span class="small text-danger">{{ m.problem }}</span></template
            >
            <template v-else
              ><strong>{{ m.person?.login ?? "nobody here" }}</strong
              ><span v-if="m.was" class="secondary">, was {{ m.was.login }}</span></template
            >
            <span v-if="m.person && m.confidential_issues" class="small text-attention"> · {{ plural(m.confidential_issues, "confidential issue") }}</span>
          </span>
        </li>
      </ul>
      <div class="pad actions">
        <button type="button" class="btn btn-primary" :disabled="busy || problems > 0" @click="apply">{{ plan.items.length === 1 ? "Make this change" : "Make these changes" }}</button>
        <button type="button" class="btn" :disabled="busy" @click="plan = undefined">Leave it</button>
      </div>
    </section>

    <section class="box" aria-labelledby="ip-h">
      <header class="box-header top">
        <h3 id="ip-h" class="hh">Accounts</h3>
        <span class="spacer" />
        <button type="button" class="btn btn-small" :disabled="busy || !list.data?.items.length" @click="download"><Icon name="download" />Download CSV</button>
        <label v-if="write" class="btn btn-small file"><Icon name="file" />Upload CSV<input type="file" accept=".csv,text/csv" class="sr-only" :disabled="busy" @change="upload" /></label>
      </header>
      <div class="pad actions">
        <input v-model.lazy="filter.q" type="search" class="input" placeholder="Login there" aria-label="Login there" maxlength="100" />
        <select v-model="filter.mapped" class="input" aria-label="Which accounts">
          <option value="">Everyone</option>
          <option value="no">Nobody here yet</option>
          <option value="yes">Someone here</option>
        </select>
      </div>
      <ErrorState v-if="list.error" :error="list.error" />
      <Loading v-else-if="!list.data" />
      <p v-else-if="!list.data.items.length" class="box-empty">{{ filter.q || filter.mapped ? "None of them." : "None yet. They appear as repositories arrive." }}</p>
      <ul v-else class="list">
        <li v-for="i in list.data.items" :key="i.id" class="item">
          <span class="grow">
            <a v-if="i.url" :href="i.url" target="_blank" rel="noopener noreferrer nofollow" class="link-plain"
              ><strong>{{ i.login }}</strong></a
            ><strong v-else>{{ i.login }}</strong
            ><span class="tag tag-outline">{{ host(i.host) }}</span>
            <span class="small secondary">wrote {{ i.wrote.toLocaleString("en") }}</span>
          </span>
          <form v-if="edit.id === i.id" class="actions" @submit.prevent="one">
            <input v-model="edit.person" class="input" placeholder="Login or email" :aria-label="`Who ${i.login} is here`" maxlength="320" autocomplete="off" spellcheck="false" autofocus />
            <button type="submit" class="btn btn-small btn-primary" :disabled="busy">Check</button>
            <button type="button" class="btn btn-small" @click="edit.id = ''">Cancel</button>
          </form>
          <template v-else>
            <span v-if="i.applying" class="small secondary">Changing…</span>
            <span v-if="i.person" class="who"><Avatar :name="i.person.login" :src="i.person.avatar_url" :size="20" />{{ i.person.login }}</span>
            <span v-else class="small secondary">Nobody here</span>
            <button v-if="write" type="button" class="btn btn-small" :disabled="busy" :aria-label="`Say who ${i.login} is`" @click="open(i)">{{ i.person ? "Change" : "Choose" }}</button>
          </template>
        </li>
      </ul>
      <p v-if="list.data?.next_cursor" class="pad"><button type="button" class="btn btn-small" :disabled="busy" @click="more">Show more</button></p>
    </section>
  </div>
</template>

<style scoped>
.back {
  margin: 0;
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

.top,
.actions,
.who {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.pad {
  margin: 0;
  padding: var(--space-3) var(--space-4);
}

.file {
  cursor: pointer;
}

.file:focus-within {
  outline: 2px solid var(--color-focus, currentcolor);
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.item {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-3);
  padding: var(--space-3) var(--space-4);
  border-top: var(--border-width) solid var(--color-border-subtle);
}

.grow {
  flex: 1;
  min-width: 0;
}

.grow .tag {
  margin: 0 var(--space-1);
}
</style>
